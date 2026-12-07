package controller

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	argov1alpha1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	argocduserv1alpha1 "github.com/snapp-incubator/argocd-complementary-operator/api/v1alpha1"
	"github.com/snapp-incubator/argocd-complementary-operator/pkg/nameset"

	"golang.org/x/crypto/bcrypt"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

const (
	defaultUserArgocdNS    = "user-argocd"
	userArgocdStaticUserCM = "argocd-cm"
	userArgocdSecret       = "argocd-secret"
	argocdUserFinalizer    = "argocd.snappcloud.io/finalizer"

	// groupMembershipAuthoritativeEnv sets the cluster-wide default for whether
	// this operator exclusively owns the OpenShift Groups it manages. See
	// groupMembershipAuthoritative.
	groupMembershipAuthoritativeEnv = "GROUP_MEMBERSHIP_AUTHORITATIVE"

	// GroupMembershipAuthoritativeAnnotation overrides that default for a single
	// ArgocdUser, in either direction — a strict project on an otherwise merging
	// cluster, or an exemption on a strict one. See
	// groupMembershipAuthoritativeFor.
	GroupMembershipAuthoritativeAnnotation = "argocd.snappcloud.io/authoritative-groups"

	// eventUserSampleSize caps how many usernames are named in an Event. Group
	// drift routinely runs into the dozens and the Kubernetes event message
	// limit is around 1KiB, so the rest are reported as a count.
	eventUserSampleSize = 5

	// ProjectsLabel moves a namespace into an Argo CD AppProject.
	// For example argocd.snappcloud.io/appproj: snapppay means the snapppay
	// AppProject can deploy resources into the labeled namespace.
	ProjectsLabel = "argocd.snappcloud.io/appproj"
	// SourceLabel lets a namespace host Argo CD Applications of an AppProject.
	// For example argocd.snappcloud.io/source: snapppay means Applications in
	// the labeled namespace can belong to the snapppay AppProject.
	SourceLabel = "argocd.snappcloud.io/source"

	// bcryptMaxPasswordLen is the longest password bcrypt accepts, in bytes.
	bcryptMaxPasswordLen = 72
	// bcryptCost is the bcrypt cost of the static-user password hashes.
	bcryptCost = 14
)

var (
	errPasswordTooLong   = errors.New("password exceeds bcrypt maximum length of 72 bytes")
	errEmptyPasswordHash = errors.New("password hash is empty")
)

// groupRoles are the roles this operator manages, one OpenShift Group each,
// named "<argocduser>-<role>".
//
//nolint:gochecknoglobals // read-only list; Go has no slice constants
var groupRoles = []string{"admin", "view", "sync"}

// UserArgocdNS is the namespace holding the AppProjects and the argocd
// static-user ConfigMap/Secret this operator manages. Configurable via the
// USER_ARGOCD_NAMESPACE env var; defaults to "user-argocd". It is also used to
// scope the manager's Secret/ConfigMap informer caches (see cmd/main.go).
//
//nolint:gochecknoglobals // resolved once from the environment at start-up and read by cmd/main.go
var UserArgocdNS = userArgocdNamespace()

// userArgocdNamespace resolves the managed namespace from USER_ARGOCD_NAMESPACE,
// falling back to defaultUserArgocdNS when the env var is empty or unset.
func userArgocdNamespace() string {
	if ns := os.Getenv("USER_ARGOCD_NAMESPACE"); ns != "" {
		return ns
	}

	return defaultUserArgocdNS
}

// groupMembershipAuthoritative reports whether the ArgocdUser spec is the sole
// source of truth for the OpenShift Groups this operator manages.
//
// When false (the default) membership is merged: users declared on the spec are
// added, and anyone added out-of-band — `oc adm groups add-users`, a Group that
// predates the CR, a name removed from git after the fact — is left in place.
// That is how a member removed from an ArgocdUser keeps their ArgoCD role
// indefinitely, so the drift is reported via a log line, an Event, and the
// argocduser_group_undeclared_members metric instead.
//
// When true the operator prunes undeclared members and deletes the Groups when
// the ArgocdUser goes away. Turn it on only once the declarations match reality:
// the same Groups can back namespace RoleBindings, so pruning revokes cluster
// access as well as the ArgoCD role.
func groupMembershipAuthoritative() bool {
	authoritative, err := strconv.ParseBool(os.Getenv(groupMembershipAuthoritativeEnv))
	if err != nil {
		return false
	}

	return authoritative
}

// groupMembershipAuthoritativeFor resolves the mode for a single ArgocdUser.
// The annotation wins over the cluster-wide default whenever it is present and
// parseable, which is what lets a cluster tighten one project at a time instead
// of revoking every undeclared membership at once.
func groupMembershipAuthoritativeFor(annotations map[string]string, clusterDefault bool) bool {
	value, ok := annotations[GroupMembershipAuthoritativeAnnotation]
	if !ok {
		return clusterDefault
	}

	authoritative, err := strconv.ParseBool(value)
	if err != nil {
		return clusterDefault
	}

	return authoritative
}

// desiredGroupUsers computes the membership an OpenShift Group should end up
// with, alongside the members it currently holds that the ArgocdUser does not
// declare. The undeclared list is reported in both modes — it is the drift —
// but only removed from the desired membership when authoritative is true.
func desiredGroupUsers(existing, declared []string, authoritative bool) ([]string, []string) {
	declaredSet := nameset.New[string]()
	for _, user := range declared {
		declaredSet.Add(user)
	}

	undeclaredSet := nameset.New[string]()

	for _, user := range existing {
		if !declaredSet.Contains(user) {
			undeclaredSet.Add(user)
		}
	}

	undeclared := make([]string, 0, undeclaredSet.Len())
	for user := range undeclaredSet.All() {
		undeclared = append(undeclared, user)
	}

	slices.Sort(undeclared)

	if authoritative {
		// mergeStringSlices with nothing to merge is just sort + dedupe.
		return mergeStringSlices(declared, nil), undeclared
	}

	return mergeStringSlices(existing, declared), undeclared
}

// summarizeUsers renders at most sample usernames, reporting the remainder as a
// count so the result stays inside the Kubernetes event message limit.
func summarizeUsers(users []string, sample int) string {
	if len(users) <= sample {
		return strings.Join(users, ", ")
	}

	return fmt.Sprintf("%s and %d more", strings.Join(users[:sample], ", "), len(users)-sample)
}

// NamespaceCache maps each team to the namespaces its AppProject may deploy
// to and the namespaces that may hold its Applications. Both reconcilers share it.
//
//nolint:gochecknoglobals // shared by both reconcilers and filled lazily from the cluster
var NamespaceCache = &SafeNsCache{
	lock:       sync.RWMutex{},
	projects:   nil,
	namespaces: nil,
	sources:    nil,
	initOnce:   sync.Once{},
	initErr:    nil,
}

func isCRDInstalled(cfg *rest.Config, gvk schema.GroupVersionKind) bool {
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return false
	}

	resources, err := discoveryClient.ServerResourcesForGroupVersion(gvk.GroupVersion().String())
	if err != nil {
		return false // Group/Version not available
	}

	for _, r := range resources.APIResources {
		if r.Kind == gvk.Kind {
			return true
		}
	}

	return false
}

func isTeamClusterAdmin(team string, clusterAdminList []string) bool {
	return slices.Contains(clusterAdminList, team)
}

// splitNonEmpty splits value by sep and drops empty, whitespace-only items.
func splitNonEmpty(value, sep string) []string {
	if value == "" {
		return nil
	}

	var result []string

	for item := range strings.SplitSeq(value, sep) {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			result = append(result, trimmed)
		}
	}

	return result
}

// clusterAdminTeams returns the teams in CLUSTER_ADMIN_TEAMS, whose
// AppProjects may deploy every cluster-scoped resource.
func clusterAdminTeams() []string {
	return splitNonEmpty(os.Getenv("CLUSTER_ADMIN_TEAMS"), ",")
}

// appProjectGVK is used to read and patch AppProject cluster resource rules
// untyped. Argo CD v2 types modelled a rule as metav1.GroupKind, with no
// `name`, so a typed read-modify-write dropped a rule's name glob and widened
// it to every resource of that kind. The untyped patch keeps every field of a
// rule, also a field that the Go types of the imported Argo CD do not know.
//
//nolint:gochecknoglobals // read-only value; Go has no struct constants
var appProjectGVK = schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "AppProject"}

// desiredClusterResourceWhitelist returns the AppProject clusterResourceWhitelist
// that an ArgocdUser asks for, in the AppProject's JSON shape. It returns nil
// when the operator must leave the cluster resource rules alone: the ArgocdUser
// sets no rules, or the team is in CLUSTER_ADMIN_TEAMS and already has */*.
func desiredClusterResourceWhitelist(team string, rules []argocduserv1alpha1.ClusterResource) []any {
	if len(rules) == 0 || isTeamClusterAdmin(team, clusterAdminTeams()) {
		return nil
	}

	whitelist := make([]any, 0, len(rules))
	for _, rule := range rules {
		item := map[string]any{"group": rule.Group, "kind": rule.Kind}
		if rule.Name != "" {
			item["name"] = rule.Name
		}

		whitelist = append(whitelist, item)
	}

	return whitelist
}

// createAppProj builds the desired AppProject of a team from NamespaceCache and the environment.
func createAppProj(team string) *argov1alpha1.AppProject {
	desiredNamespaces := NamespaceCache.GetNamespaces(team)
	destinations := make([]argov1alpha1.ApplicationDestination, 0, len(desiredNamespaces))

	for _, desiredNamespace := range desiredNamespaces {
		destinations = append(destinations, argov1alpha1.ApplicationDestination{
			Namespace: desiredNamespace,
			Server:    "*",
		})
	}

	sources := NamespaceCache.GetSources(team)

	// Get public repos
	repoEnv := os.Getenv("PUBLIC_REPOS")
	repoList := splitNonEmpty(repoEnv, ",")

	// Get cluster scoped teams
	teamList := clusterAdminTeams()

	includeAllGroupKind := []argov1alpha1.ClusterResourceRestrictionItem{
		{
			Group: "*",
			Kind:  "*",
		},
	}

	//nolint:godox // still open: the AppProject is matched by name, not by label
	// TODO: Update to use labels instead of extracting name
	appProj := &argov1alpha1.AppProject{
		Name:      team,
		Namespace: UserArgocdNS,
		Spec: argov1alpha1.AppProjectSpec{
			SourceRepos:      repoList,
			Destinations:     destinations,
			SourceNamespaces: sources,
			NamespaceResourceBlacklist: []metav1.GroupKind{
				{
					Group: "",
					Kind:  "LimitRange",
				},
			},
			Roles: appProjRoles(team),
		},
	}

	if isTeamClusterAdmin(team, teamList) {
		appProj.Spec.ClusterResourceWhitelist = includeAllGroupKind
	} else {
		appProj.Spec.ClusterResourceBlacklist = includeAllGroupKind
	}

	return appProj
}

// appProjRoles returns the admin, view and sync roles of the team's AppProject.
func appProjRoles(team string) []argov1alpha1.ProjectRole {
	return []argov1alpha1.ProjectRole{
		{
			Groups: []string{team + "-admin", team + "-admin" + "-ci"},
			Name:   team + "-admin",
			Policies: []string{
				"p, proj:" + team + ":" + team + "-admin, applications, *, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-admin, repositories, *, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-admin, exec, create, " + team + "/*, allow",
			},
		},
		{
			Groups: []string{
				team + "-admin",
				team + "-admin" + "-ci",
				team + "-view",
				team + "-view" + "-ci",
			},
			Name: team + "-view",
			Policies: []string{
				"p, proj:" + team + ":" + team + "-view, applications, get, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-view, repositories, get, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-view, logs, get, " + team + "/*, allow",
			},
		},
		{
			Groups: []string{
				team + "-sync",
				team + "-sync" + "-ci",
			},
			Name: team + "-sync",
			Policies: []string{
				"p, proj:" + team + ":" + team + "-sync, applications, get, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, applications, sync, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, applications, action/apps/Deployment/restart, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, applications, action/apps/StatefulSet/restart, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, applications, action/apps/DaemonSet/restart, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, repositories, get, " + team + "/*, allow",
				"p, proj:" + team + ":" + team + "-sync, logs, get, " + team + "/*, allow",
			},
		},
	}
}

// hashPassword returns the bcrypt hash of password.
func hashPassword(password string) (string, error) {
	if len(password) > bcryptMaxPasswordLen {
		return "", errPasswordTooLong
	}
	//nolint:godox // still open: the minimum length below is not enforced yet
	// TODO: Apply this
	// if len(password) < 8 && len(password) != 0 {
	// 	return "", fmt.Errorf("password must be at least 8 characters")
	// }
	bytes, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", fmt.Errorf("bcrypt failed: %w", err)
	}
	// Validate hash is not empty
	if string(bytes) == "" {
		return "", errEmptyPasswordHash
	}

	return string(bytes), err
}

// mergeStringSlices returns the sorted union of first and second, without duplicates.
func mergeStringSlices(first, second []string) []string {
	set := nameset.New[string]()

	// Add the first items to the set
	for _, item := range first {
		set.Add(item)
	}

	// Add the second items to the set (duplicates are automatically handled)
	for _, item := range second {
		set.Add(item)
	}

	// Convert back to a slice
	result := make([]string, 0, set.Len())
	for item := range set.All() {
		result = append(result, item)
	}

	slices.Sort(result)

	return result
}
