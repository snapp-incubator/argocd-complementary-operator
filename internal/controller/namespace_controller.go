/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	stderrors "errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	argov1alpha1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/go-logr/logr"
	"github.com/snapp-incubator/argocd-complementary-operator/pkg/nameset"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// NamespaceReconciler reconciles a Namespace object.
type NamespaceReconciler struct {
	client.Client

	Scheme *runtime.Scheme
	// mu serializes all reconciliations to prevent lost AppProject updates.
	// Each reconcile performs a read-modify-write cycle (read cache → update
	// cache → update AppProject) that must be atomic. Without this mutex, two
	// concurrent namespace reconciliations for the same project could both read
	// stale cache state and the second AppProject write would overwrite the first.
	// Per-project locking is possible but adds complexity (lock ordering for
	// multi-project namespaces, deadlock risk) with little practical benefit
	// given the low write rate.
	mu sync.Mutex
}

// SafeNsCache keeps, under a lock, which namespaces belong to which AppProjects
// and which namespaces may hold each AppProject's Applications.
type SafeNsCache struct {
	lock       sync.RWMutex
	projects   map[string]nameset.Nameset[string]
	namespaces map[string]nameset.Nameset[string]
	sources    map[string]nameset.Nameset[string]
	initOnce   sync.Once
	initErr    error
}

// TrustSource lets namespace ns hold Applications of project proj.
func (c *SafeNsCache) TrustSource(ns, proj string) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if _, ok := c.sources[ns]; !ok {
		c.sources[ns] = nameset.New[string]()
	}

	c.sources[ns].Add(proj)
}

// UnTrustSource stops namespace ns from holding Applications of project proj.
func (c *SafeNsCache) UnTrustSource(ns, proj string) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if nset, ok := c.sources[ns]; ok {
		nset.Remove(proj)
	}
}

// JoinProject will add given namespace into given project.
// It will update both upward and downward edges in AppProjectNameset and NamespaceNameset.
func (c *SafeNsCache) JoinProject(ns, proj string) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if _, ok := c.projects[ns]; !ok {
		c.projects[ns] = nameset.New[string]()
	}

	if _, ok := c.namespaces[proj]; !ok {
		c.namespaces[proj] = nameset.New[string]()
	}

	c.projects[ns].Add(proj)
	c.namespaces[proj].Add(ns)
}

// LeaveProject will remove given namespace from given project.
// It will update both upward and downward edges in AppProjectNameset and NamespaceNameset.
func (c *SafeNsCache) LeaveProject(ns, proj string) {
	c.lock.Lock()
	defer c.lock.Unlock()

	if nset, ok := c.projects[ns]; ok {
		nset.Remove(proj)
	}

	if nset, ok := c.namespaces[proj]; ok {
		nset.Remove(ns)
	}
}

// ForgetNamespace removes the namespace from every project it was a destination
// of and from every project whose Applications it could hold. It returns those
// projects, sorted, so the caller can update their AppProjects.
func (c *SafeNsCache) ForgetNamespace(ns string) []string {
	c.lock.Lock()
	defer c.lock.Unlock()

	affected := nameset.New[string]()

	if projs, ok := c.projects[ns]; ok {
		for proj := range projs.All() {
			affected.Add(proj)

			if nset, ok := c.namespaces[proj]; ok {
				nset.Remove(ns)
			}
		}

		delete(c.projects, ns)
	}

	if projs, ok := c.sources[ns]; ok {
		for proj := range projs.All() {
			affected.Add(proj)
		}

		delete(c.sources, ns)
	}

	return slices.Sorted(affected.All())
}

// GetProjects returns a sorted copy of the projects the given namespace is a
// destination of.
func (c *SafeNsCache) GetProjects(ns string) []string {
	c.lock.RLock()
	defer c.lock.RUnlock()

	if c.projects[ns].Len() == 0 {
		return []string{}
	}

	return slices.Sorted(c.projects[ns].All())
}

// GetNamespaces returns a sorted copy of the destination namespaces of the
// given AppProject. The order is fixed so that the AppProject destinations
// compare equal from one reconcile to the next.
func (c *SafeNsCache) GetNamespaces(proj string) []string {
	c.lock.RLock()
	defer c.lock.RUnlock()

	if c.namespaces[proj].Len() == 0 {
		return []string{}
	}

	return slices.Sorted(c.namespaces[proj].All())
}

// GetSources returns a sorted copy of the namespaces that may hold
// Applications of the given AppProject.
func (c *SafeNsCache) GetSources(proj string) []string {
	c.lock.RLock()
	defer c.lock.RUnlock()

	result := make([]string, 0, len(c.sources))

	for k, v := range c.sources {
		if v.Contains(proj) {
			result = append(result, k)
		}
	}

	slices.Sort(result)

	return result
}

// InitOrPass fills the cache from the AppProjects in UserArgocdNS on its first
// call and returns the result of that first call on every later one.
func (c *SafeNsCache) InitOrPass(ctx context.Context, r *NamespaceReconciler) error {
	c.initOnce.Do(func() {
		c.lock.Lock()
		defer c.lock.Unlock()

		appProjList := &argov1alpha1.AppProjectList{}

		c.namespaces = make(map[string]nameset.Nameset[string])
		c.projects = make(map[string]nameset.Nameset[string])
		c.sources = make(map[string]nameset.Nameset[string])

		err := r.List(ctx, appProjList,
			&client.ListOptions{Namespace: UserArgocdNS},
		)
		if err != nil {
			c.initErr = err

			return
		}

		for _, apItem := range appProjList.Items {
			for _, dest := range apItem.Spec.Destinations {
				if apItem.Name == "default" {
					continue
				}
				// Directly manipulate maps instead of calling JoinProject to avoid
				// re-acquiring the lock (we already hold it).
				if _, ok := c.projects[dest.Namespace]; !ok {
					c.projects[dest.Namespace] = nameset.New[string]()
				}

				if _, ok := c.namespaces[apItem.Name]; !ok {
					c.namespaces[apItem.Name] = nameset.New[string]()
				}

				c.projects[dest.Namespace].Add(apItem.Name)
				c.namespaces[apItem.Name].Add(dest.Namespace)
			}
		}
	})

	return c.initErr
}

//+kubebuilder:rbac:groups=core,resources=namespaces,verbs=get;list;watch
//+kubebuilder:rbac:groups=core,resources=namespaces/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=core,resources=namespaces/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state. It reads
// the namespace's project and source labels into NamespaceCache and updates the
// AppProjects that the namespace joined or left.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.10.0/pkg/reconcile
func (r *NamespaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	logger := log.FromContext(ctx)
	logger.Info("reconciling namespace", "namespace", req.NamespacedName)

	err := NamespaceCache.InitOrPass(ctx, r)
	if err != nil {
		return ctrl.Result{}, err
	}

	ns := &corev1.Namespace{}

	// First Fetch Phase
	err = r.Get(ctx, req.NamespacedName, ns)
	if err != nil {
		if errors.IsNotFound(err) {
			r.reconcileDeletedNamespace(ctx, logger, req.Name)

			// Request object not found, could have been deleted after reconcile request.
			// Owned objects are automatically garbage collected. For additional cleanup logic use finalizers.
			// Return and don't requeue
			return ctrl.Result{}, nil
		}

		// Error reading the object - requeue the request.
		logger.Error(err, "failed to get namespace resource, requeuing the request", "namespace", req.NamespacedName)

		return ctrl.Result{}, fmt.Errorf("get namespace %s: %w", req.Name, err)
	}

	// A namespace in deletion cannot take new resources, so it leaves its
	// projects now rather than when the API server finally removes it.
	if !ns.DeletionTimestamp.IsZero() {
		r.reconcileDeletedNamespace(ctx, logger, req.Name)

		return ctrl.Result{}, nil
	}

	syncNamespaceSources(logger, req.Name, ns.GetLabels()[SourceLabel])

	projectsToAdd, projectsToRemove := syncNamespaceProjects(logger, req.Name, ns.GetLabels()[ProjectsLabel])

	var reconciliationErrors []error

	logger.Info("reconciling (by adding) projects/teams", "len", projectsToAdd.Len())

	for t := range projectsToAdd.All() {
		logger.Info("reconciling (by adding) project/team", "name", t)

		err := r.reconcileAppProject(ctx, logger, t)
		if err != nil {
			logger.Error(err, "error while reconciling project", "name", t)
			reconciliationErrors = append(reconciliationErrors, err)
		}
	}

	logger.Info("reconciling (by removing) projects/teams", "len", len(projectsToRemove))

	for _, t := range projectsToRemove {
		logger.Info("reconciling (by removing) project/team", "name", t)

		err := r.reconcileAppProject(ctx, logger, t)
		if err != nil {
			logger.Error(err, "error while reconciling project", "name", t)
			reconciliationErrors = append(reconciliationErrors, err)
		}
	}

	return ctrl.Result{}, stderrors.Join(reconciliationErrors...)
}

// SetupWithManager sets up the controller with the Manager.
func (r *NamespaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Namespace{}).
		Complete(r)
	if err != nil {
		return fmt.Errorf("set up namespace controller: %w", err)
	}

	return nil
}

// reconcileDeletedNamespace removes a deleted (or deleting) namespace from
// NamespaceCache and reconciles the AppProjects it was a destination or a
// source of, so that they drop it. It logs errors and does not return them.
func (r *NamespaceReconciler) reconcileDeletedNamespace(ctx context.Context, logger logr.Logger, namespace string) {
	logger.Info("namespace is deleted, removing it from its projects", "namespace", namespace)

	oldTeams := NamespaceCache.ForgetNamespace(namespace)
	for _, t := range oldTeams {
		err := r.reconcileAppProject(ctx, logger, t)
		if err != nil {
			logger.Error(err, "failed to reconcile appproject for not found resource error recovery", "name", t)

			continue
		}

		logger.Info("successfully reconciled appproject for not found resource error recovery", "name", t)
	}
}

// syncNamespaceSources updates NamespaceCache so that the namespace is trusted
// by exactly the projects named in its source label.
func syncNamespaceSources(logger logr.Logger, namespace, label string) {
	// current namespace is trusted by the teams that are mentioned in the laebl.
	sourcesToAdd := labelToProjects(label)

	currentSources := NamespaceCache.GetSources(namespace)

	for _, source := range currentSources {
		if !sourcesToAdd.Contains(source) {
			logger.Info("namespace cannot contain applications belongs to project", "namespace", namespace, "project", source)
			NamespaceCache.UnTrustSource(namespace, source)
		} else {
			sourcesToAdd.Remove(source)
			logger.Info("namespace can contain applications belongs to project", "namespace", namespace, "project", source)
			NamespaceCache.TrustSource(namespace, source)
		}
	}

	for source := range sourcesToAdd.All() {
		logger.Info("namespace can contain applications belongs to project", "namespace", namespace, "source", source)
		NamespaceCache.TrustSource(namespace, source)
	}
}

// syncNamespaceProjects updates NamespaceCache so that the namespace is a
// destination of exactly the projects named in its projects label. It returns
// the projects the namespace joined and the projects it left.
func syncNamespaceProjects(logger logr.Logger, namespace, label string) (nameset.Nameset[string], []string) {
	// current namespace can be used by these argocd projects to deploy resources.
	projectsToAdd := labelToProjects(label)
	projectsToRemove := make([]string, 0)
	currentProjects := NamespaceCache.GetProjects(namespace)

	for _, t := range currentProjects {
		if !projectsToAdd.Contains(t) {
			projectsToRemove = append(projectsToRemove, t)
			logger.Info("removing namespace from project destinations", "namespace", namespace, "project", t)
			NamespaceCache.LeaveProject(namespace, t)
		} else {
			projectsToAdd.Remove(t)
			logger.Info("adding namespace to project destinations", "namespace", namespace, "project", t)
			NamespaceCache.JoinProject(namespace, t)
		}
	}

	for t := range projectsToAdd.All() {
		logger.Info("adding namespace to project destinations", "namespace", namespace, "project", t)
		NamespaceCache.JoinProject(namespace, t)
	}

	return projectsToAdd, projectsToRemove
}

// reconcileAppProject create an argocd project and change the current argocd project to be compatible with it.
// it is called everytime a label changed, so when you remove a policy or etc it will not be called.
func (r *NamespaceReconciler) reconcileAppProject(ctx context.Context, logger logr.Logger, team string) error {
	appProj := createAppProj(team)

	// Check if AppProject does not exist and create a new one
	found := &argov1alpha1.AppProject{}

	err := r.Get(ctx, types.NamespacedName{Name: team, Namespace: UserArgocdNS}, found)
	if err != nil {
		if errors.IsNotFound(err) {
			logger.Info("AppProject not found, skipping update (will be created by ArgocdUser)", "AppProject", team)

			return nil
		}

		return fmt.Errorf("error getting AppProject: %w", err)
	}

	// If AppProject already exist, check if it is deeply equal with desrired state on destinations and source namespaces
	// Patch only these fields; see ArgocdUserReconciler.reconcileAppProject.
	base := found.DeepCopy()
	needsUpdate := syncAppProjectNamespaces(logger, team, found, appProj)

	// Only update if something changed
	if needsUpdate {
		logger.Info("Updating AppProject", "AppProject", team)

		err := r.Patch(ctx, found, client.MergeFrom(base))
		if err != nil {
			logger.Error(err, "Failed to update AppProject", "AppProject", team)

			return fmt.Errorf("patch AppProject %s: %w", team, err)
		}
	} else {
		logger.Info("AppProject is up to date, no changes needed", "AppProject", team)
	}

	return nil
}

// syncAppProjectNamespaces copies the destinations and source namespaces of
// appProj into found when they differ, and reports whether it changed found.
func syncAppProjectNamespaces(logger logr.Logger, team string, found, appProj *argov1alpha1.AppProject) bool {
	needsUpdate := false

	var bothEmpty bool
	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.Destinations) == 0 && len(appProj.Spec.Destinations) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(appProj.Spec.Destinations, found.Spec.Destinations) {
		logger.Info("Found AppProject Destinations is not equad to desired one, doing the upgrade", "AppProject", team)
		logger.Info("Destinations differ", "existing", found.Spec.Destinations, "desired", appProj.Spec.Destinations)
		found.Spec.Destinations = appProj.Spec.Destinations
		needsUpdate = true
	}

	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.SourceNamespaces) == 0 && len(appProj.Spec.SourceNamespaces) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(appProj.Spec.SourceNamespaces, found.Spec.SourceNamespaces) {
		logger.Info("Found AppProject SourceNamespaces is not equal to desired one, doing the upgrade", "AppProject", team)
		logger.Info("SourceNamespaces differ",
			"existing", found.Spec.SourceNamespaces, "desired", appProj.Spec.SourceNamespaces)
		found.Spec.SourceNamespaces = appProj.Spec.SourceNamespaces
		needsUpdate = true
	}

	return needsUpdate
}

// labelToProjects will convert period separated label value to actual nameset.
func labelToProjects(label string) nameset.Nameset[string] {
	result := nameset.New[string]()

	if label == "" {
		return result
	}

	for project := range strings.SplitSeq(label, ".") {
		if project != "" {
			result.Add(project)
		}
	}

	return result
}
