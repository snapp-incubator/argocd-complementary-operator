package controller

import (
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"

	argocduserv1alpha1 "github.com/snapp-incubator/argocd-complementary-operator/api/v1alpha1"
	"github.com/snapp-incubator/argocd-complementary-operator/pkg/nameset"
)

const (
	testSourceNS = "source-ns"
	testTeamA    = "team-a"
	testTeamB    = "team-b"
	testTeamC    = "team-c"

	testUndeclaredUser = "pouya@snapp-box.com"
	testDeclaredUser   = "sina@snapp-box.com"

	testTrue  = "true"
	testFalse = "false"
)

func mustUnsetenv(t *testing.T, key string) {
	t.Helper()

	err := os.Unsetenv(key)
	if err != nil {
		t.Fatalf("failed to unset env var %s: %v", key, err)
	}
}

func TestUserArgocdNamespace(t *testing.T) {
	t.Run("defaults when unset", func(t *testing.T) {
		t.Setenv("USER_ARGOCD_NAMESPACE", "")

		if got := userArgocdNamespace(); got != defaultUserArgocdNS {
			t.Errorf("expected default %q, got %q", defaultUserArgocdNS, got)
		}
	})

	t.Run("honors env override", func(t *testing.T) {
		t.Setenv("USER_ARGOCD_NAMESPACE", "custom-argocd")

		if got := userArgocdNamespace(); got != "custom-argocd" {
			t.Errorf("expected %q, got %q", "custom-argocd", got)
		}
	})
}

func setupAppProjTest(t *testing.T) func() *SafeNsCache {
	t.Helper()

	origCache := NamespaceCache

	t.Cleanup(func() { NamespaceCache = origCache })

	return func() *SafeNsCache {
		return &SafeNsCache{
			projects:   make(map[string]nameset.Nameset[string]),
			namespaces: make(map[string]nameset.Nameset[string]),
			sources:    make(map[string]nameset.Nameset[string]),
			lock:       sync.RWMutex{},
			initOnce:   sync.Once{},
			initErr:    nil,
		}
	}
}

func TestHashPassword(t *testing.T) {
	t.Parallel()

	t.Run("valid password returns verifiable hash", func(t *testing.T) {
		t.Parallel()

		hash, err := hashPassword("mysecretpass")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if hash == "" {
			t.Fatal("hash should not be empty")
		}

		err = bcrypt.CompareHashAndPassword([]byte(hash), []byte("mysecretpass"))
		if err != nil {
			t.Errorf("hash does not match original password: %v", err)
		}
	})

	t.Run("wrong password does not match hash", func(t *testing.T) {
		t.Parallel()

		hash, err := hashPassword("correctpassword")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		err = bcrypt.CompareHashAndPassword([]byte(hash), []byte("wrongpassword"))
		if err == nil {
			t.Error("wrong password should not match the hash")
		}
	})

	t.Run("password exceeding 72 bytes returns error", func(t *testing.T) {
		t.Parallel()

		longPass := strings.Repeat("a", 73)

		_, err := hashPassword(longPass)
		if err == nil {
			t.Error("expected error for password exceeding 72 bytes")
		}

		if !strings.Contains(err.Error(), "72 bytes") {
			t.Errorf("error message should mention 72 bytes limit, got: %v", err)
		}
	})

	t.Run("exactly 72 bytes password succeeds", func(t *testing.T) {
		t.Parallel()

		pass := strings.Repeat("b", 72)

		hash, err := hashPassword(pass)
		if err != nil {
			t.Fatalf("unexpected error for 72-byte password: %v", err)
		}

		err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(pass))
		if err != nil {
			t.Errorf("hash does not match 72-byte password: %v", err)
		}
	})

	t.Run("empty password succeeds", func(t *testing.T) {
		t.Parallel()

		hash, err := hashPassword("")
		if err != nil {
			t.Fatalf("unexpected error for empty password: %v", err)
		}

		err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(""))
		if err != nil {
			t.Errorf("hash does not match empty password: %v", err)
		}
	})

	t.Run("different passwords produce different hashes", func(t *testing.T) {
		t.Parallel()

		hash1, err := hashPassword("pass1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		hash2, err := hashPassword("pass2")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if hash1 == hash2 {
			t.Error("different passwords should produce different hashes")
		}
	})
}

func TestMergeStringSlices(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		a, b     []string
		expected []string
	}{
		{
			name:     "non-overlapping slices",
			a:        []string{"b", "a"},
			b:        []string{"d", "c"},
			expected: []string{"a", "b", "c", "d"},
		},
		{
			name:     "overlapping slices are deduplicated",
			a:        []string{"a", "b", "c"},
			b:        []string{"b", "c", "d"},
			expected: []string{"a", "b", "c", "d"},
		},
		{
			name:     "identical slices",
			a:        []string{"x", "y"},
			b:        []string{"x", "y"},
			expected: []string{"x", "y"},
		},
		{
			name:     "first empty",
			a:        []string{},
			b:        []string{"a", "b"},
			expected: []string{"a", "b"},
		},
		{
			name:     "second empty",
			a:        []string{"a", "b"},
			b:        []string{},
			expected: []string{"a", "b"},
		},
		{
			name:     "both empty",
			a:        []string{},
			b:        []string{},
			expected: []string{},
		},
		{
			name:     "both nil",
			a:        nil,
			b:        nil,
			expected: []string{},
		},
		{
			name:     "result is sorted",
			a:        []string{"z", "m"},
			b:        []string{"a", "f"},
			expected: []string{"a", "f", "m", "z"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := mergeStringSlices(tt.a, tt.b)
			if len(result) != len(tt.expected) {
				t.Fatalf("expected length %d, got %d: %v", len(tt.expected), len(result), result)
			}

			for i, v := range result {
				if v != tt.expected[i] {
					t.Errorf("index %d: expected %q, got %q", i, tt.expected[i], v)
				}
			}
		})
	}
}

func TestIsTeamClusterAdmin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		team     string
		list     []string
		expected bool
	}{
		{
			name:     "team is in the list",
			team:     testTeamA,
			list:     []string{testTeamA, testTeamB},
			expected: true,
		},
		{
			name:     "team is not in the list",
			team:     testTeamC,
			list:     []string{testTeamA, testTeamB},
			expected: false,
		},
		{
			name:     "empty list",
			team:     testTeamA,
			list:     []string{},
			expected: false,
		},
		{
			name:     "nil list",
			team:     testTeamA,
			list:     nil,
			expected: false,
		},
		{
			name:     "empty team name",
			team:     "",
			list:     []string{testTeamA},
			expected: false,
		},
		{
			name:     "single item list matching",
			team:     testTeamA,
			list:     []string{testTeamA},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := isTeamClusterAdmin(tt.team, tt.list)
			if result != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, result)
			}
		})
	}
}

//nolint:paralleltest // mutates the package-level NamespaceCache and environment variables
func TestCreateAppProjStructure(t *testing.T) {
	newCache := setupAppProjTest(t)

	t.Run("basic structure", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("my-team")

		if proj.Name != "my-team" {
			t.Errorf("expected name 'my-team', got %q", proj.Name)
		}

		if proj.Namespace != UserArgocdNS {
			t.Errorf("expected namespace %q, got %q", UserArgocdNS, proj.Namespace)
		}

		if len(proj.Spec.Roles) != 3 {
			t.Fatalf("expected 3 roles, got %d", len(proj.Spec.Roles))
		}

		if proj.Spec.Roles[0].Name != "my-team-admin" {
			t.Errorf("expected admin role name 'my-team-admin', got %q", proj.Spec.Roles[0].Name)
		}

		if proj.Spec.Roles[1].Name != "my-team-view" {
			t.Errorf("expected view role name 'my-team-view', got %q", proj.Spec.Roles[1].Name)
		}

		if proj.Spec.Roles[2].Name != "my-team-sync" {
			t.Errorf("expected sync role name 'my-team-sync', got %q", proj.Spec.Roles[2].Name)
		}
	})

	t.Run("admin role policies", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		adminPolicies := proj.Spec.Roles[0].Policies

		expectedPolicies := []string{
			"p, proj:team-x:team-x-admin, applications, *, team-x/*, allow",
			"p, proj:team-x:team-x-admin, repositories, *, team-x/*, allow",
			"p, proj:team-x:team-x-admin, exec, create, team-x/*, allow",
		}
		if len(adminPolicies) != len(expectedPolicies) {
			t.Fatalf("expected %d admin policies, got %d", len(expectedPolicies), len(adminPolicies))
		}

		for i, p := range expectedPolicies {
			if adminPolicies[i] != p {
				t.Errorf("admin policy %d: expected %q, got %q", i, p, adminPolicies[i])
			}
		}
	})

	t.Run("view role policies", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		viewPolicies := proj.Spec.Roles[1].Policies

		expectedPolicies := []string{
			"p, proj:team-x:team-x-view, applications, get, team-x/*, allow",
			"p, proj:team-x:team-x-view, repositories, get, team-x/*, allow",
			"p, proj:team-x:team-x-view, logs, get, team-x/*, allow",
		}
		if len(viewPolicies) != len(expectedPolicies) {
			t.Fatalf("expected %d view policies, got %d", len(expectedPolicies), len(viewPolicies))
		}

		for i, p := range expectedPolicies {
			if viewPolicies[i] != p {
				t.Errorf("view policy %d: expected %q, got %q", i, p, viewPolicies[i])
			}
		}
	})

	t.Run("admin role groups", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		adminGroups := proj.Spec.Roles[0].Groups

		expectedGroups := []string{"team-x-admin", "team-x-admin-ci"}
		if len(adminGroups) != len(expectedGroups) {
			t.Fatalf("expected %d admin groups, got %d", len(expectedGroups), len(adminGroups))
		}

		for i, g := range expectedGroups {
			if adminGroups[i] != g {
				t.Errorf("admin group %d: expected %q, got %q", i, g, adminGroups[i])
			}
		}
	})

	t.Run("view role groups include admin groups", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		viewGroups := proj.Spec.Roles[1].Groups

		expectedGroups := []string{"team-x-admin", "team-x-admin-ci", "team-x-view", "team-x-view-ci"}
		if len(viewGroups) != len(expectedGroups) {
			t.Fatalf("expected %d view groups, got %d", len(expectedGroups), len(viewGroups))
		}

		for i, g := range expectedGroups {
			if viewGroups[i] != g {
				t.Errorf("view group %d: expected %q, got %q", i, g, viewGroups[i])
			}
		}
	})

	t.Run("sync role policies", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		syncPolicies := proj.Spec.Roles[2].Policies

		expectedPolicies := []string{
			"p, proj:team-x:team-x-sync, applications, get, team-x/*, allow",
			"p, proj:team-x:team-x-sync, applications, sync, team-x/*, allow",
			"p, proj:team-x:team-x-sync, applications, action/apps/Deployment/restart, team-x/*, allow",
			"p, proj:team-x:team-x-sync, applications, action/apps/StatefulSet/restart, team-x/*, allow",
			"p, proj:team-x:team-x-sync, applications, action/apps/DaemonSet/restart, team-x/*, allow",
			"p, proj:team-x:team-x-sync, repositories, get, team-x/*, allow",
			"p, proj:team-x:team-x-sync, logs, get, team-x/*, allow",
		}
		if len(syncPolicies) != len(expectedPolicies) {
			t.Fatalf("expected %d sync policies, got %d", len(expectedPolicies), len(syncPolicies))
		}

		for i, p := range expectedPolicies {
			if syncPolicies[i] != p {
				t.Errorf("sync policy %d: expected %q, got %q", i, p, syncPolicies[i])
			}
		}
	})

	t.Run("sync role groups", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		syncGroups := proj.Spec.Roles[2].Groups

		expectedGroups := []string{"team-x-sync", "team-x-sync-ci"}
		if len(syncGroups) != len(expectedGroups) {
			t.Fatalf("expected %d sync groups, got %d", len(expectedGroups), len(syncGroups))
		}

		for i, g := range expectedGroups {
			if syncGroups[i] != g {
				t.Errorf("sync group %d: expected %q, got %q", i, g, syncGroups[i])
			}
		}
	})
}

//nolint:paralleltest // mutates the package-level NamespaceCache and environment variables
func TestCreateAppProjResources(t *testing.T) {
	newCache := setupAppProjTest(t)

	t.Run("namespace blacklist always contains LimitRange", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")

		blacklist := proj.Spec.NamespaceResourceBlacklist
		if len(blacklist) != 1 {
			t.Fatalf("expected 1 blacklisted resource, got %d", len(blacklist))
		}

		if blacklist[0].Group != "" || blacklist[0].Kind != "LimitRange" {
			t.Errorf("expected LimitRange in core group, got Group=%q Kind=%q", blacklist[0].Group, blacklist[0].Kind)
		}
	})

	t.Run("non-admin team gets ClusterResourceBlacklist", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("regular-team")
		if len(proj.Spec.ClusterResourceBlacklist) != 1 {
			t.Fatalf("expected 1 ClusterResourceBlacklist entry, got %d", len(proj.Spec.ClusterResourceBlacklist))
		}

		if proj.Spec.ClusterResourceBlacklist[0].Group != "*" || proj.Spec.ClusterResourceBlacklist[0].Kind != "*" {
			t.Error("expected wildcard ClusterResourceBlacklist")
		}

		if len(proj.Spec.ClusterResourceWhitelist) != 0 {
			t.Error("non-admin team should not have ClusterResourceWhitelist")
		}
	})

	t.Run("admin team gets ClusterResourceWhitelist", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		t.Setenv("CLUSTER_ADMIN_TEAMS", "admin-team,other-team")

		proj := createAppProj("admin-team")
		if len(proj.Spec.ClusterResourceWhitelist) != 1 {
			t.Fatalf("expected 1 ClusterResourceWhitelist entry, got %d", len(proj.Spec.ClusterResourceWhitelist))
		}

		if proj.Spec.ClusterResourceWhitelist[0].Group != "*" || proj.Spec.ClusterResourceWhitelist[0].Kind != "*" {
			t.Error("expected wildcard ClusterResourceWhitelist")
		}

		if len(proj.Spec.ClusterResourceBlacklist) != 0 {
			t.Error("admin team should not have ClusterResourceBlacklist")
		}
	})

	t.Run("PUBLIC_REPOS populates SourceRepos", func(t *testing.T) {
		NamespaceCache = newCache()

		t.Setenv("PUBLIC_REPOS", "https://github.com/org/repo1,https://github.com/org/repo2")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if len(proj.Spec.SourceRepos) != 2 {
			t.Fatalf("expected 2 source repos, got %d", len(proj.Spec.SourceRepos))
		}

		if proj.Spec.SourceRepos[0] != "https://github.com/org/repo1" {
			t.Errorf("expected first repo 'https://github.com/org/repo1', got %q", proj.Spec.SourceRepos[0])
		}

		if proj.Spec.SourceRepos[1] != "https://github.com/org/repo2" {
			t.Errorf("expected second repo 'https://github.com/org/repo2', got %q", proj.Spec.SourceRepos[1])
		}
	})

	t.Run("empty PUBLIC_REPOS results in nil SourceRepos", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if proj.Spec.SourceRepos != nil {
			t.Errorf("expected nil SourceRepos, got %v", proj.Spec.SourceRepos)
		}
	})

	t.Run("destinations come from NamespaceCache", func(t *testing.T) {
		NamespaceCache = newCache()
		NamespaceCache.JoinProject("ns-a", "team-x")
		NamespaceCache.JoinProject("ns-b", "team-x")
		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if len(proj.Spec.Destinations) != 2 {
			t.Fatalf("expected 2 destinations, got %d", len(proj.Spec.Destinations))
		}

		nsList := make(map[string]bool)
		for _, d := range proj.Spec.Destinations {
			nsList[d.Namespace] = true
			if d.Server != "*" {
				t.Errorf("expected server '*', got %q", d.Server)
			}
		}

		if !nsList["ns-a"] || !nsList["ns-b"] {
			t.Errorf("expected destinations to contain ns-a and ns-b, got %v", nsList)
		}
	})

	t.Run("source namespaces come from NamespaceCache", func(t *testing.T) {
		NamespaceCache = newCache()
		NamespaceCache.TrustSource(testSourceNS, "team-x")
		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if len(proj.Spec.SourceNamespaces) != 1 {
			t.Fatalf("expected 1 source namespace, got %d", len(proj.Spec.SourceNamespaces))
		}

		if proj.Spec.SourceNamespaces[0] != testSourceNS {
			t.Errorf("expected source namespace %q, got %q", testSourceNS, proj.Spec.SourceNamespaces[0])
		}
	})

	t.Run("no destinations when cache is empty for team", func(t *testing.T) {
		NamespaceCache = newCache()

		mustUnsetenv(t, "PUBLIC_REPOS")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if len(proj.Spec.Destinations) != 0 {
			t.Errorf("expected 0 destinations, got %d", len(proj.Spec.Destinations))
		}
	})

	t.Run("PUBLIC_REPOS with spaces are trimmed", func(t *testing.T) {
		NamespaceCache = newCache()

		t.Setenv("PUBLIC_REPOS", " repo1 , repo2 ")
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		proj := createAppProj("team-x")
		if len(proj.Spec.SourceRepos) != 2 {
			t.Fatalf("expected 2 source repos, got %d", len(proj.Spec.SourceRepos))
		}

		if proj.Spec.SourceRepos[0] != "repo1" {
			t.Errorf("expected trimmed 'repo1', got %q", proj.Spec.SourceRepos[0])
		}

		if proj.Spec.SourceRepos[1] != "repo2" {
			t.Errorf("expected trimmed 'repo2', got %q", proj.Spec.SourceRepos[1])
		}
	})
}

func TestLabelToProjects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		label    string
		expected []string
	}{
		{
			name:     "single project",
			label:    testTeamA,
			expected: []string{testTeamA},
		},
		{
			name:     "multiple projects separated by dots",
			label:    "team-a.team-b.team-c",
			expected: []string{testTeamA, testTeamB, testTeamC},
		},
		{
			name:     "empty string",
			label:    "",
			expected: []string{},
		},
		{
			name:     "trailing dots ignored",
			label:    "team-a.",
			expected: []string{testTeamA},
		},
		{
			name:     "leading dots ignored",
			label:    ".team-a",
			expected: []string{testTeamA},
		},
		{
			name:     "consecutive dots ignored",
			label:    "team-a..team-b",
			expected: []string{testTeamA, testTeamB},
		},
		{
			name:     "only dots",
			label:    "...",
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := labelToProjects(tt.label)
			if result.Len() != len(tt.expected) {
				t.Fatalf("expected %d projects, got %d", len(tt.expected), result.Len())
			}

			for _, exp := range tt.expected {
				if !result.Contains(exp) {
					t.Errorf("expected result to contain %q", exp)
				}
			}
		})
	}
}

func TestGroupMembershipAuthoritative(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		unset    bool
		expected bool
	}{
		{name: "defaults to merge when unset", value: "", unset: true, expected: false},
		{name: "empty is merge", value: "", unset: false, expected: false},
		{name: testTrue, value: testTrue, unset: false, expected: true},
		{name: "True", value: "True", unset: false, expected: true},
		{name: "1", value: "1", unset: false, expected: true},
		{name: testFalse, value: testFalse, unset: false, expected: false},
		{name: "garbage falls back to merge", value: "yes-please", unset: false, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.unset {
				mustUnsetenv(t, groupMembershipAuthoritativeEnv)
			} else {
				t.Setenv(groupMembershipAuthoritativeEnv, tt.value)
			}

			if got := groupMembershipAuthoritative(); got != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, got)
			}
		})
	}
}

func TestDesiredGroupUsers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		existing           []string
		declared           []string
		authoritative      bool
		expectedDesired    []string
		expectedUndeclared []string
	}{
		{
			name:               "merge keeps a member the spec dropped",
			existing:           []string{testUndeclaredUser, testDeclaredUser},
			declared:           []string{testDeclaredUser},
			authoritative:      false,
			expectedDesired:    []string{testUndeclaredUser, testDeclaredUser},
			expectedUndeclared: []string{testUndeclaredUser},
		},
		{
			name:               "authoritative prunes a member the spec dropped",
			existing:           []string{testUndeclaredUser, testDeclaredUser},
			declared:           []string{testDeclaredUser},
			authoritative:      true,
			expectedDesired:    []string{testDeclaredUser},
			expectedUndeclared: []string{testUndeclaredUser},
		},
		{
			name:               "authoritative empties a group with nothing declared",
			existing:           []string{"a", "b"},
			declared:           nil,
			authoritative:      true,
			expectedDesired:    []string{},
			expectedUndeclared: []string{"a", "b"},
		},
		{
			name:               "merge keeps everyone when nothing is declared",
			existing:           []string{"a", "b"},
			declared:           nil,
			authoritative:      false,
			expectedDesired:    []string{"a", "b"},
			expectedUndeclared: []string{"a", "b"},
		},
		{
			name:               "declared members are added in both modes",
			existing:           []string{"a"},
			declared:           []string{"a", "b"},
			authoritative:      false,
			expectedDesired:    []string{"a", "b"},
			expectedUndeclared: []string{},
		},
		{
			name:               "no drift when they already match",
			existing:           []string{"a", "b"},
			declared:           []string{"b", "a"},
			authoritative:      true,
			expectedDesired:    []string{"a", "b"},
			expectedUndeclared: []string{},
		},
		{
			name:               "duplicates in the live group are reported once",
			existing:           []string{"a", "a", "b"},
			declared:           []string{"b"},
			authoritative:      true,
			expectedDesired:    []string{"b"},
			expectedUndeclared: []string{"a"},
		},
		{
			name:               "results are sorted",
			existing:           []string{"z", "m"},
			declared:           []string{"f", "a"},
			authoritative:      true,
			expectedDesired:    []string{"a", "f"},
			expectedUndeclared: []string{"m", "z"},
		},
	}

	assertEqual := func(t *testing.T, label string, got, expected []string) {
		t.Helper()

		if len(got) != len(expected) {
			t.Fatalf("%s: expected %v, got %v", label, expected, got)
		}

		for i, v := range got {
			if v != expected[i] {
				t.Errorf("%s index %d: expected %q, got %q", label, i, expected[i], v)
			}
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			desired, undeclared := desiredGroupUsers(tt.existing, tt.declared, tt.authoritative)
			assertEqual(t, "desired", desired, tt.expectedDesired)
			assertEqual(t, "undeclared", undeclared, tt.expectedUndeclared)
		})
	}
}

func TestSummarizeUsers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		users    []string
		sample   int
		expected string
	}{
		{name: "empty", users: nil, sample: 3, expected: ""},
		{name: "under the sample size", users: []string{"a", "b"}, sample: 3, expected: "a, b"},
		{name: "exactly the sample size", users: []string{"a", "b", "c"}, sample: 3, expected: "a, b, c"},
		{name: "over the sample size", users: []string{"a", "b", "c", "d", "e"}, sample: 3, expected: "a, b, c and 2 more"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := summarizeUsers(tt.users, tt.sample); got != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestGroupMembershipAuthoritativeFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		annotations    map[string]string
		clusterDefault bool
		expected       bool
	}{
		{name: "no annotations falls back to the cluster default", annotations: nil, clusterDefault: true, expected: true},
		{
			name:           "unrelated annotations fall back",
			annotations:    map[string]string{"other": testTrue},
			clusterDefault: false,
			expected:       false,
		},
		{
			name:           "opts a single project in on a merging cluster",
			annotations:    map[string]string{GroupMembershipAuthoritativeAnnotation: testTrue},
			clusterDefault: false,
			expected:       true,
		},
		{
			name:           "exempts a single project on a strict cluster",
			annotations:    map[string]string{GroupMembershipAuthoritativeAnnotation: testFalse},
			clusterDefault: true,
			expected:       false,
		},
		{
			name:           "garbage falls back to the cluster default",
			annotations:    map[string]string{GroupMembershipAuthoritativeAnnotation: "sure"},
			clusterDefault: true,
			expected:       true,
		},
		{
			name:           "empty value falls back to the cluster default",
			annotations:    map[string]string{GroupMembershipAuthoritativeAnnotation: ""},
			clusterDefault: false,
			expected:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := groupMembershipAuthoritativeFor(tt.annotations, tt.clusterDefault); got != tt.expected {
				t.Errorf("expected %v, got %v", tt.expected, got)
			}
		})
	}
}

//nolint:paralleltest // sets environment variables, which t.Parallel forbids
func TestDesiredClusterResourceWhitelist(t *testing.T) {
	crdRule := argocduserv1alpha1.ClusterResource{
		Group: "apiextensions.k8s.io",
		Kind:  "CustomResourceDefinition",
		Name:  "*.example.io",
	}

	t.Run("no rules leaves the project alone", func(t *testing.T) {
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		if got := desiredClusterResourceWhitelist("team-x", nil); got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})

	t.Run("cluster admin team leaves the project alone", func(t *testing.T) {
		t.Setenv("CLUSTER_ADMIN_TEAMS", "team-x")

		if got := desiredClusterResourceWhitelist("team-x", []argocduserv1alpha1.ClusterResource{crdRule}); got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})

	t.Run("rules become the whitelist, name only when set", func(t *testing.T) {
		mustUnsetenv(t, "CLUSTER_ADMIN_TEAMS")

		got := desiredClusterResourceWhitelist("team-x", []argocduserv1alpha1.ClusterResource{
			crdRule,
			{Group: "", Kind: "Namespace"},
		})

		want := []any{
			map[string]any{"group": "apiextensions.k8s.io", "kind": "CustomResourceDefinition", "name": "*.example.io"},
			map[string]any{"group": "", "kind": "Namespace"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("expected %v, got %v", want, got)
		}
	})
}
