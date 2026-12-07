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

// Package controller holds the ArgocdUser and Namespace reconcilers.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	argov1alpha1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/go-logr/logr"
	"golang.org/x/crypto/bcrypt"

	userv1 "github.com/openshift/api/user/v1"
	argocduserv1alpha1 "github.com/snapp-incubator/argocd-complementary-operator/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"k8s.io/client-go/tools/events"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

//nolint:gochecknoglobals // read-only value; Go has no struct constants
var gvk = userv1.GroupVersion.WithKind("Group")

// ArgocdUserReconciler reconciles a ArgocdUser object.
type ArgocdUserReconciler struct {
	client.Client

	Scheme            *runtime.Scheme
	Recorder          events.EventRecorder
	mu                sync.Mutex
	GroupCRDInstalled bool
	// GroupMembershipAuthoritative is the cluster-wide default for whether the
	// ArgocdUser spec is the sole source of truth for the OpenShift Groups this
	// operator manages. Resolved from the GROUP_MEMBERSHIP_AUTHORITATIVE env var
	// in SetupWithManager, and overridable per ArgocdUser through the
	// argocd.snappcloud.io/authoritative-groups annotation. See
	// groupMembershipAuthoritative for what it changes.
	GroupMembershipAuthoritative bool
}

//+kubebuilder:rbac:groups=argocd.snappcloud.io,resources=argocdusers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=argocd.snappcloud.io,resources=argocdusers/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=argocd.snappcloud.io,resources=argocdusers/finalizers,verbs=update
//+kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// ArgocdUser is cluster-scoped, so its Events are recorded in the "default"
// namespace — hence the cluster-wide grant rather than one scoped to the
// operator's own namespace.
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch
//+kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
//+kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=user.openshift.io,resources=groups,verbs=get;list;watch;create;update;patch;delete
//nolint:lll // kubebuilder RBAC markers must stay on one line
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterroles,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=argoproj.io,resources=appprojects,verbs=get;list;watch;create;update;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state. It makes
// the ClusterRole, ClusterRoleBinding, AppProject, Argo CD static users and
// OpenShift Groups of the ArgocdUser match its spec, and cleans them up when
// the ArgocdUser is deleted.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.9.2/pkg/reconcile
func (r *ArgocdUserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("Reconciling ArgocdUser", "request", req.NamespacedName)

	argocduserName := req.Name

	argocduser := &argocduserv1alpha1.ArgocdUser{}

	err := r.Get(ctx, req.NamespacedName, argocduser)
	if err != nil {
		if errors.IsNotFound(err) {
			logger.Error(err, "ArgocdUser not found", "request", req.NamespacedName)

			return ctrl.Result{}, nil
		}

		logger.Error(err, "Failed to get ArgocdUser")

		return ctrl.Result{}, fmt.Errorf("get ArgocdUser %s: %w", argocduserName, err)
	}

	// Check if the ArgocdUser is being deleted
	if !argocduser.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalizeArgocdUser(ctx, argocduser)
	}

	// Add finalizer if not present (for new resources)
	if !controllerutil.ContainsFinalizer(argocduser, argocdUserFinalizer) {
		controllerutil.AddFinalizer(argocduser, argocdUserFinalizer)

		err = r.Update(ctx, argocduser)
		if err != nil {
			logger.Error(err, "Failed to add finalizer")

			return ctrl.Result{}, fmt.Errorf("add finalizer to ArgocdUser %s: %w", argocduserName, err)
		}
	}

	err = r.reconcileClusterRole(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed to reconcile ClusterRole", "ArgocdUser", argocduser)

		return ctrl.Result{}, err
	}

	err = r.reconcileClusterRoleBinding(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed to reconcile ClusterRoleBinding", "ArgocdUser", argocduser)

		return ctrl.Result{}, err
	}

	err = r.reconcileAppProject(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed to reconcile AppProject", "Argocduser/AppProject", argocduserName)

		return ctrl.Result{}, err
	}

	err = r.reconcileArgocdStaticUser(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed create argocd static user admin")

		return ctrl.Result{}, err
	}

	return ctrl.Result{}, nil
}

// UpdateUserArgocdConfig makes the Argo CD static CI user of one ArgocdUser
// role exist: it declares the account in the argocd-cm ConfigMap and stores
// the bcrypt hash of ciPass in the argocd-secret Secret when the stored hash
// is missing or does not match.
func (r *ArgocdUserReconciler) UpdateUserArgocdConfig(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser, roleName string, ciPass string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	logger := log.FromContext(ctx)

	// Reconcile argocd-cm
	accountKey := "accounts." + argocduser.Name + "-" + roleName + "-ci"
	expectedValue := "apiKey,login"
	configMap := &corev1.ConfigMap{}

	err := r.Get(ctx, types.NamespacedName{Name: userArgocdStaticUserCM, Namespace: UserArgocdNS}, configMap)
	if err != nil {
		if errors.IsNotFound(err) {
			logger.Error(err, "Argocd ConfigMap not found", "ConfigMap", userArgocdStaticUserCM)
		} else {
			logger.Error(err, "Failed to get ConfigMap")
		}

		return fmt.Errorf("get ConfigMap %s: %w", userArgocdStaticUserCM, err)
	}
	// Only patch if value differs
	if configMap.Data[accountKey] != expectedValue {
		patch := client.MergeFrom(configMap.DeepCopy())

		configMap.Data[accountKey] = expectedValue

		err = r.Patch(ctx, configMap, patch)
		if err != nil {
			logger.Error(err, "Failed to patch ConfigMap")

			return fmt.Errorf("patch ConfigMap %s: %w", userArgocdStaticUserCM, err)
		}

		logger.Info("Updated ConfigMap account", "key", accountKey)
	}

	// Reconcile argocd-secret
	passwordKey := "accounts." + argocduser.Name + "-" + roleName + "-ci.password"

	secret := &corev1.Secret{}

	err = r.Get(ctx, types.NamespacedName{Name: userArgocdSecret, Namespace: UserArgocdNS}, secret)
	if err != nil {
		if errors.IsNotFound(err) {
			logger.Error(err, "Argocd Secret not found", "Secret", userArgocdSecret)
		} else {
			logger.Error(err, "Failed to get Secret")
		}

		return fmt.Errorf("get Secret %s: %w", userArgocdSecret, err)
	}
	// Only patch if value differs or doesn't exists
	value, exists := secret.Data[passwordKey]
	if !exists {
		return r.patchCIPasswordHash(ctx, secret, passwordKey, ciPass, argocduser.Name+"-"+roleName)
	}

	err = bcrypt.CompareHashAndPassword(value, []byte(ciPass))
	if err != nil {
		// If password exists but is not equal to the desired one
		logger.Info("Going to update password. Password hash mismatch for user",
			"Argocduser-role", argocduser.Name+"-"+roleName)

		return r.patchCIPasswordHash(ctx, secret, passwordKey, ciPass, argocduser.Name+"-"+roleName)
	}

	return nil
}

// ReconcileArgoUsersGroup brings the OpenShift Group backing one ArgocdUser role
// in line with the users declared on the spec. Undeclared members are always
// reported; whether they are removed depends on GroupMembershipAuthoritative.
func (r *ArgocdUserReconciler) ReconcileArgoUsersGroup(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser, roleName string, argoUsers []string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	logger := log.FromContext(ctx)

	// Check if Group CRD is registered in the scheme, to ignore this in integration tests
	if !r.GroupCRDInstalled {
		logger.Info("Group CRD not registered in scheme, skipping group management")

		return nil
	}

	groupName := argocduser.Name + "-" + roleName
	group := &userv1.Group{}

	err := r.Get(ctx, types.NamespacedName{Name: groupName}, group)
	if err != nil {
		if errors.IsNotFound(err) {
			desiredGroup := &userv1.Group{
				Name:  groupName,
				Users: argoUsers,
			}
			logger.Info("Creating the group", "Group", groupName)

			err = r.Create(ctx, desiredGroup)
			if err != nil {
				logger.Error(err, "Failed to create group", "Group", groupName)

				return fmt.Errorf("create Group %s: %w", groupName, err)
			}

			undeclaredGroupMembers.WithLabelValues(argocduser.Name, roleName, groupName).Set(0)
			logger.Info("Successfully created Group", "Group", groupName)

			return nil
		}

		logger.Error(err, "Failed to get group", "Group", groupName)

		return fmt.Errorf("get Group %s: %w", groupName, err)
	}

	authoritative := groupMembershipAuthoritativeFor(argocduser.Annotations, r.GroupMembershipAuthoritative)
	desiredUsers, undeclaredUsers := desiredGroupUsers(group.Users, argoUsers, authoritative)
	undeclaredGroupMembers.WithLabelValues(argocduser.Name, roleName, groupName).Set(float64(len(undeclaredUsers)))

	r.reportUndeclaredGroupMembers(logger, argocduser, roleName, groupName, undeclaredUsers, authoritative)

	// Only update if the users changed. group.Users is userv1.OptionalNames, so
	// reflect.DeepEqual against a []string is never true; compare the elements.
	if !slices.Equal([]string(group.Users), desiredUsers) {
		logger.Info("Updating group users", "Group", groupName,
			"existingCount", len(group.Users), "newCount", len(desiredUsers))
		logger.Info("Users differ", "existing", group.Users, "desired", desiredUsers)
		group.Users = desiredUsers

		err = r.Update(ctx, group)
		if err != nil {
			logger.Error(err, "Failed to update group", "Group", groupName)

			return fmt.Errorf("update Group %s: %w", groupName, err)
		}

		logger.Info("Successfully updated group users", "Group", groupName)
	} else {
		logger.Info("Group users already up to date, skipping update", "Group", groupName)
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ArgocdUserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.GroupCRDInstalled = isCRDInstalled(mgr.GetConfig(), gvk)

	r.GroupMembershipAuthoritative = groupMembershipAuthoritative()
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorder("argocduser-controller")
	}

	mgr.GetLogger().Info("Group membership mode resolved",
		"authoritative", r.GroupMembershipAuthoritative, "env", groupMembershipAuthoritativeEnv)

	builder := ctrl.NewControllerManagedBy(mgr).
		For(&argocduserv1alpha1.ArgocdUser{}).
		Owns(&rbacv1.ClusterRole{}).
		Owns(&rbacv1.ClusterRoleBinding{}).
		Watches(
			&corev1.ConfigMap{},
			handler.EnqueueRequestsFromMapFunc(r.enqueueAllArgocdUsers(userArgocdStaticUserCM)),
		).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.enqueueAllArgocdUsers(userArgocdSecret)),
		).
		Watches(
			&argov1alpha1.AppProject{},
			handler.EnqueueRequestsFromMapFunc(r.argocdUserForAppProject),
		)

	// Conditionally add Group watch only if the CRD is registered
	if r.GroupCRDInstalled {
		builder = builder.Watches(
			&userv1.Group{},
			handler.EnqueueRequestsFromMapFunc(argocdUserForGroup),
		)
	}

	err := builder.Complete(r)
	if err != nil {
		return fmt.Errorf("set up ArgocdUser controller: %w", err)
	}

	return nil
}

// groupMembersEventAction is the action of every Event the reconciler records:
// all of them report on the members of an OpenShift Group.
const groupMembersEventAction = "SyncGroupMembers"

// patchCIPasswordHash stores the bcrypt hash of ciPass under passwordKey in
// the argocd-secret Secret. userRole names the static user in the logs.
func (r *ArgocdUserReconciler) patchCIPasswordHash(
	ctx context.Context, secret *corev1.Secret, passwordKey, ciPass, userRole string,
) error {
	logger := log.FromContext(ctx)

	hash, err := hashPassword(ciPass)
	if err != nil {
		logger.Error(err, "Failed to hash ciPassword", "Argocduser-role", userRole)

		return fmt.Errorf("password hashing failed: %w", err)
	}

	patch := client.MergeFrom(secret.DeepCopy())
	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}

	secret.Data[passwordKey] = []byte(hash)

	err = r.Patch(ctx, secret, patch)
	if err != nil {
		logger.Error(err, "Failed to patch Secret", "Argocduser-role", userRole)

		return fmt.Errorf("patch Secret %s: %w", userArgocdSecret, err)
	}

	logger.Info("Updated Secret password", "key", passwordKey)

	return nil
}

// eventf records an Event on the ArgocdUser, tolerating a nil recorder so the
// reconciler stays usable when constructed directly (as the tests do).
func (r *ArgocdUserReconciler) eventf(
	argocduser *argocduserv1alpha1.ArgocdUser, eventType, reason, messageFmt string, args ...any,
) {
	if r.Recorder == nil {
		return
	}

	r.Recorder.Eventf(argocduser, nil, eventType, reason, groupMembersEventAction, messageFmt, args...)
}

// finalizeArgocdUser cleans up the resources of an ArgocdUser that is being
// deleted and then removes its finalizer. It does nothing when the finalizer
// is already gone.
func (r *ArgocdUserReconciler) finalizeArgocdUser(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)

	if !controllerutil.ContainsFinalizer(argocduser, argocdUserFinalizer) {
		return nil
	}

	// Run cleanup logic
	err := r.cleanupResources(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed to cleanup resources")

		return err
	}

	// Remove the finalizer
	controllerutil.RemoveFinalizer(argocduser, argocdUserFinalizer)

	err = r.Update(ctx, argocduser)
	if err != nil {
		logger.Error(err, "Failed to remove finalizer")

		return fmt.Errorf("remove finalizer from ArgocdUser %s: %w", argocduser.Name, err)
	}

	return nil
}

// reconcileClusterRole makes the ClusterRole that lets the ArgocdUser's admins
// read and edit the ArgocdUser match the desired one.
func (r *ArgocdUserReconciler) reconcileClusterRole(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)
	clusterRoleName := argocduser.Name + "-argocduser-clusterrole"

	//nolint:godox // still open: the ClusterRole is tracked by name, not by label
	// TODO: Update to use specific label with the corresponding `Argocduser` name, for watching and tracking
	// Define the desired ClusterRole
	desiredClusterRole := &rbacv1.ClusterRole{
		Name: clusterRoleName,
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups:     []string{"argocd.snappcloud.io"},
				Resources:     []string{"argocdusers"},
				ResourceNames: []string{argocduser.Name},
				Verbs:         []string{"get", "list", "watch", "patch", "update"},
			},
		},
	}
	// Set ArgocdUser as the owner of ClusterRole
	err := controllerutil.SetControllerReference(argocduser, desiredClusterRole, r.Scheme)
	if err != nil {
		logger.Error(err, "Failed to set Argocduser as owner reference on ClusterRole ",
			"ArgocdUser", argocduser.Name, "ClusterRole", clusterRoleName)

		return fmt.Errorf("set owner of ClusterRole %s: %w", clusterRoleName, err)
	}
	// Try to get existing ClusterRole
	existingClusterRole := &rbacv1.ClusterRole{}

	err = r.Get(ctx, types.NamespacedName{Name: clusterRoleName}, existingClusterRole)
	if err != nil {
		if errors.IsNotFound(err) {
			// Create new ClusterRole
			logger.Info("Creating ClusterRole", "ClusterRole", clusterRoleName)

			err = r.Create(ctx, desiredClusterRole)
			if err != nil {
				logger.Error(err, "Failed to create ClusterRole")

				return fmt.Errorf("create ClusterRole %s: %w", clusterRoleName, err)
			}

			logger.Info("Successfully created ClusterRole", "ClusterRole", clusterRoleName)

			return nil
		}

		logger.Error(err, "Failed to get ClusterRole", "ClusterRole", clusterRoleName)

		return fmt.Errorf("get ClusterRole %s: %w", clusterRoleName, err)
	}

	needsUpdate := false
	// Update existing ClusterRole if OwnerReferences differs
	if !reflect.DeepEqual(existingClusterRole.OwnerReferences, desiredClusterRole.OwnerReferences) {
		logger.Info("Updating OwnerReferences of ClusterRole", "ClusterRole", clusterRoleName)

		existingClusterRole.OwnerReferences = desiredClusterRole.OwnerReferences
		needsUpdate = true
	}
	// Update existing ClusterRole if rules differ
	if !reflect.DeepEqual(existingClusterRole.Rules, desiredClusterRole.Rules) {
		logger.Info("Updating Rules of ClusterRole", "ClusterRole", clusterRoleName)

		existingClusterRole.Rules = desiredClusterRole.Rules
		needsUpdate = true
	}
	// Only update if something changed
	if needsUpdate {
		logger.Info("Updating ClusterRole", "ClusterRole", clusterRoleName)

		err = r.Update(ctx, existingClusterRole)
		if err != nil {
			logger.Error(err, "Failed to update ClusterRole", "ClusterRole", clusterRoleName)

			return fmt.Errorf("update ClusterRole %s: %w", clusterRoleName, err)
		}

		logger.Info("Successfully updated ClusterRole", "ClusterRole", clusterRoleName)
	}

	return nil
}

// reconcileClusterRoleBinding makes the ClusterRoleBinding that binds the
// ArgocdUser's admins to its ClusterRole match the desired one.
func (r *ArgocdUserReconciler) reconcileClusterRoleBinding(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)
	clusterRoleBindingName := argocduser.Name + "-argocduser-clusterrolebinding"
	clusterRoleName := argocduser.Name + "-argocduser-clusterrole"

	//nolint:godox // still open: the ClusterRoleBinding is tracked by name, not by label
	// TODO: Update to use specific label with the corresponding `Argocduser` name, for watching and tracking
	// Build subjects from admin users
	subjects := make([]rbacv1.Subject, 0, len(argocduser.Spec.Admin.Users))
	for _, user := range argocduser.Spec.Admin.Users {
		subjects = append(subjects, rbacv1.Subject{
			Kind:     "User",
			APIGroup: "rbac.authorization.k8s.io",
			Name:     user,
		})
	}

	// Define the desired ClusterRoleBinding
	desiredClusterRoleBinding := &rbacv1.ClusterRoleBinding{
		Name: clusterRoleBindingName,
		RoleRef: rbacv1.RoleRef{
			APIGroup: "rbac.authorization.k8s.io",
			Kind:     "ClusterRole",
			Name:     clusterRoleName,
		},
		Subjects: subjects,
	}

	// Set ArgocdUser as the owner of ClusterRoleBinding
	err := controllerutil.SetControllerReference(argocduser, desiredClusterRoleBinding, r.Scheme)
	if err != nil {
		logger.Error(err, "Failed to set Argocduser as owner reference on ClusterRoleBinding ",
			"ArgocdUser", argocduser.Name, "ClusterRoleBinding", clusterRoleBindingName)

		return fmt.Errorf("set owner of ClusterRoleBinding %s: %w", clusterRoleBindingName, err)
	}

	// Try to get existing ClusterRoleBinding
	existingClusterRoleBinding := &rbacv1.ClusterRoleBinding{}

	err = r.Get(ctx, types.NamespacedName{Name: clusterRoleBindingName}, existingClusterRoleBinding)
	if err != nil {
		if errors.IsNotFound(err) {
			// Create new ClusterRoleBinding
			logger.Info("Creating ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)

			err = r.Create(ctx, desiredClusterRoleBinding)
			if err != nil {
				logger.Error(err, "Failed to create ClusterRoleBinding")

				return fmt.Errorf("create ClusterRoleBinding %s: %w", clusterRoleBindingName, err)
			}

			logger.Info("Successfully created ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)

			return nil
		}

		logger.Error(err, "Failed to get ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)

		return fmt.Errorf("get ClusterRoleBinding %s: %w", clusterRoleBindingName, err)
	}

	needsUpdate, needsRecreate := syncClusterRoleBinding(logger, existingClusterRoleBinding, desiredClusterRoleBinding)

	if needsRecreate {
		return r.recreateClusterRoleBinding(ctx, existingClusterRoleBinding, desiredClusterRoleBinding)
	}

	if needsUpdate {
		logger.Info("Updating ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)

		err = r.Update(ctx, existingClusterRoleBinding)
		if err != nil {
			logger.Error(err, "Failed to update ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)

			return fmt.Errorf("update ClusterRoleBinding %s: %w", clusterRoleBindingName, err)
		}

		logger.Info("Successfully updated ClusterRoleBinding", "ClusterRoleBinding", clusterRoleBindingName)
	}

	return nil
}

// syncClusterRoleBinding copies the owner references and subjects of desired
// into existing when they differ. It reports whether existing must be updated,
// and whether it must be recreated because its RoleRef differs.
func syncClusterRoleBinding(logger logr.Logger, existing, desired *rbacv1.ClusterRoleBinding) (bool, bool) {
	needsUpdate := false
	needsRecreate := false
	// Update existing ClusterRoleBinding if OwnerReferences differ
	if !reflect.DeepEqual(existing.OwnerReferences, desired.OwnerReferences) {
		logger.Info("Updating OwnerReferences of ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

		existing.OwnerReferences = desired.OwnerReferences
		needsUpdate = true
	}
	// Update existing ClusterRoleBinding if subjects differ
	if !reflect.DeepEqual(existing.Subjects, desired.Subjects) {
		logger.Info("Updating ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

		existing.Subjects = desired.Subjects
		needsUpdate = true
	}
	// Update existing ClusterRoleBinding if RoleRef differ
	// Kubernetes does not allow updating RoleRef on ClusterRoleBindings. It should be recreated.
	if !reflect.DeepEqual(existing.RoleRef, desired.RoleRef) {
		logger.Info("RoleRef changed, ClusterRoleBinding should be recreated", "ClusterRoleBinding", desired.Name)

		needsRecreate = true
	}

	return needsUpdate, needsRecreate
}

// recreateClusterRoleBinding deletes existing and creates desired in its place,
// because Kubernetes does not allow a change to the RoleRef of a binding.
func (r *ArgocdUserReconciler) recreateClusterRoleBinding(
	ctx context.Context, existing, desired *rbacv1.ClusterRoleBinding,
) error {
	logger := log.FromContext(ctx)

	logger.Info("Recreating ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

	err := r.Delete(ctx, existing)
	if err != nil {
		logger.Error(err, "Failed to delete ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

		return fmt.Errorf("delete ClusterRoleBinding %s: %w", desired.Name, err)
	}

	err = r.Create(ctx, desired)
	if err != nil {
		logger.Error(err, "Failed to recreate ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

		return fmt.Errorf("recreate ClusterRoleBinding %s: %w", desired.Name, err)
	}

	logger.Info("Successfully recreated ClusterRoleBinding", "ClusterRoleBinding", desired.Name)

	return nil
}

// reconcileAppProject create an argocd project and change the current argocd project to be compatible with it.
// it is called everytime a label changed, so when you remove a policy or etc it will not be called.
func (r *ArgocdUserReconciler) reconcileAppProject(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)
	appProjectName := argocduser.Name

	desiredAppProject := createAppProj(appProjectName)
	if desiredClusterResourceWhitelist(appProjectName, argocduser.Spec.ClusterResourceWhitelist) != nil {
		// Create without the default */* blacklist; with an empty whitelist the
		// new project denies every cluster resource until
		// reconcileClusterResources sets the whitelist right after.
		desiredAppProject.Spec.ClusterResourceBlacklist = nil
	}

	// Check if AppProject does not exist and create a new one
	found := &argov1alpha1.AppProject{}

	err := r.Get(ctx, types.NamespacedName{Name: appProjectName, Namespace: UserArgocdNS}, found)
	if err != nil {
		if errors.IsNotFound(err) {
			logger.Info("Creating the AppProject", "AppProject", appProjectName)

			err = r.Create(ctx, desiredAppProject)
			if err != nil {
				logger.Error(err, "Failed to create AppProject", "AppProject", appProjectName)

				return fmt.Errorf("create AppProject %s: %w", appProjectName, err)
			}

			logger.Info("Successfully created AppProject", "AppProject", appProjectName)

			return r.reconcileClusterResources(ctx, argocduser)
		}

		logger.Error(err, "Failed to get AppProject", "AppProject", appProjectName)

		return fmt.Errorf("get AppProject %s: %w", appProjectName, err)
	}

	desiredAppProject.Spec.SourceRepos = mergeStringSlices(desiredAppProject.Spec.SourceRepos, found.Spec.SourceRepos)

	// Patch only the fields changed below. A full Update would write back every
	// field as the vendored Argo CD v2 types know it, dropping what they do not
	// model (such as the `name` of a cluster resource rule).
	base := found.DeepCopy()
	needsUpdate := syncArgocdUserAppProject(logger, found, desiredAppProject)

	// Only update if something changed
	if needsUpdate {
		logger.Info("Updating AppProject", "AppProject", appProjectName)

		err = r.Patch(ctx, found, client.MergeFrom(base))
		if err != nil {
			logger.Error(err, "Failed to update AppProject", "AppProject", appProjectName)

			return fmt.Errorf("patch AppProject %s: %w", appProjectName, err)
		}
	} else {
		logger.Info("AppProject is up to date, no changes needed", "AppProject", appProjectName)
	}

	return r.reconcileClusterResources(ctx, argocduser)
}

// syncArgocdUserAppProject copies the destinations, source namespaces, roles
// and source repositories of desiredAppProject into found when they differ,
// and reports whether it changed found.
//
//nolint:cyclop // one flat check per AppProject field; splitting it hides which fields are compared
func syncArgocdUserAppProject(logger logr.Logger, found, desiredAppProject *argov1alpha1.AppProject) bool {
	appProjectName := desiredAppProject.Name
	needsUpdate := false

	var bothEmpty bool
	// 1. Fix Destinations (source of truth: NamespaceCache)
	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.Destinations) == 0 && len(desiredAppProject.Spec.Destinations) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(found.Spec.Destinations, desiredAppProject.Spec.Destinations) {
		logger.Info("Updating AppProject Destinations from Namespaces", "AppProject", appProjectName,
			"existingCount", len(found.Spec.Destinations), "desiredCount", len(desiredAppProject.Spec.Destinations))
		found.Spec.Destinations = desiredAppProject.Spec.Destinations
		needsUpdate = true
	}
	// 2. Fix SourceNamespaces (source of truth: NamespaceCache)
	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.SourceNamespaces) == 0 && len(desiredAppProject.Spec.SourceNamespaces) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(found.Spec.SourceNamespaces, desiredAppProject.Spec.SourceNamespaces) {
		logger.Info("Updating AppProject SourceNamespaces from NamespaceCache", "AppProject", appProjectName,
			"existingCount", len(found.Spec.SourceNamespaces), "desiredCount", len(desiredAppProject.Spec.SourceNamespaces))
		found.Spec.SourceNamespaces = desiredAppProject.Spec.SourceNamespaces
		needsUpdate = true
	}
	// 3. Fix Roles (managed by ArgocdUser)
	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.Roles) == 0 && len(desiredAppProject.Spec.Roles) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(found.Spec.Roles, desiredAppProject.Spec.Roles) {
		logger.Info("Updating AppProject Roles", "AppProject", desiredAppProject)
		found.Spec.Roles = desiredAppProject.Spec.Roles
		needsUpdate = true
	}
	// 4. Merge SourceRepos (additive - preserve manually added repos)
	// First, we check length to prevent considering nil and [] as not equal in reflect.DeepEqual
	bothEmpty = (len(found.Spec.SourceRepos) == 0 && len(desiredAppProject.Spec.SourceRepos) == 0)
	// Then check with reflect.DeepEqual
	if !bothEmpty && !reflect.DeepEqual(found.Spec.SourceRepos, desiredAppProject.Spec.SourceRepos) {
		logger.Info("Updating AppProject SourceRepos", "AppProject", appProjectName,
			"existingCount", len(found.Spec.SourceRepos), "newCount", len(desiredAppProject.Spec.SourceRepos))
		found.Spec.SourceRepos = desiredAppProject.Spec.SourceRepos
		needsUpdate = true
	}

	return needsUpdate
}

// reconcileClusterResources makes the AppProject's cluster resource rules match
// spec.clusterResourceWhitelist: that list becomes the clusterResourceWhitelist
// and the clusterResourceBlacklist is removed. It does nothing when
// desiredClusterResourceWhitelist returns nil, so the rules of an ArgocdUser
// without the field stay as they are. The AppProject is read and patched
// untyped so that a rule's `name` glob survives.
func (r *ArgocdUserReconciler) reconcileClusterResources(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)

	desired := desiredClusterResourceWhitelist(argocduser.Name, argocduser.Spec.ClusterResourceWhitelist)
	if desired == nil {
		return nil
	}

	found := &unstructured.Unstructured{}
	found.SetGroupVersionKind(appProjectGVK)

	err := r.Get(ctx, types.NamespacedName{Name: argocduser.Name, Namespace: UserArgocdNS}, found)
	if err != nil {
		logger.Error(err, "Failed to get AppProject", "AppProject", argocduser.Name)

		return fmt.Errorf("get AppProject %s: %w", argocduser.Name, err)
	}

	whitelist, _, err := unstructured.NestedSlice(found.Object, "spec", "clusterResourceWhitelist")
	if err != nil {
		return fmt.Errorf("reading clusterResourceWhitelist of AppProject %s: %w", argocduser.Name, err)
	}

	_, hasBlacklist, err := unstructured.NestedFieldNoCopy(found.Object, "spec", "clusterResourceBlacklist")
	if err != nil {
		return fmt.Errorf("reading clusterResourceBlacklist of AppProject %s: %w", argocduser.Name, err)
	}

	if !hasBlacklist && reflect.DeepEqual(whitelist, desired) {
		return nil
	}

	patch, err := json.Marshal(map[string]any{
		"spec": map[string]any{
			"clusterResourceWhitelist": desired,
			"clusterResourceBlacklist": nil,
		},
	})
	if err != nil {
		return fmt.Errorf("encode cluster resource patch of AppProject %s: %w", argocduser.Name, err)
	}

	logger.Info("Updating AppProject cluster resource rules", "AppProject", argocduser.Name, "whitelist", desired)

	err = r.Patch(ctx, found, client.RawPatch(types.MergePatchType, patch))
	if err != nil {
		logger.Error(err, "Failed to update AppProject cluster resource rules", "AppProject", argocduser.Name)

		return fmt.Errorf("patch cluster resource rules of AppProject %s: %w", argocduser.Name, err)
	}

	return nil
}

// reconcileArgocdStaticUser reconciles the Argo CD static CI user and the
// OpenShift Group of each role (admin, view and sync) of the ArgocdUser.
func (r *ArgocdUserReconciler) reconcileArgocdStaticUser(
	ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser,
) error {
	logger := log.FromContext(ctx)
	// For admin
	err := r.UpdateUserArgocdConfig(ctx, argocduser, "admin", argocduser.Spec.Admin.CIPass)
	if err != nil {
		logger.Error(err, "Failed to create argocd static user configs", "ArgocdUser", argocduser.Name, "role", "admin")

		return err
	}

	err = r.ReconcileArgoUsersGroup(ctx, argocduser, "admin", argocduser.Spec.Admin.Users)
	if err != nil {
		logger.Error(err, "Failed to update OpenShift groups for Argocduser", "ArgocdUser", argocduser.Name, "role", "admin")

		return err
	}

	// For view role
	err = r.UpdateUserArgocdConfig(ctx, argocduser, "view", argocduser.Spec.View.CIPass)
	if err != nil {
		logger.Error(err, "Failed to create argocd static user configs", "ArgocdUser", argocduser.Name, "role", "view")

		return err
	}

	err = r.ReconcileArgoUsersGroup(ctx, argocduser, "view", argocduser.Spec.View.Users)
	if err != nil {
		logger.Error(err, "Failed to update OpenShift groups for Argocduser", "ArgocdUser", argocduser.Name, "role", "view")

		return err
	}

	// For sync role (view + applications,sync)
	err = r.UpdateUserArgocdConfig(ctx, argocduser, "sync", argocduser.Spec.Sync.CIPass)
	if err != nil {
		logger.Error(err, "Failed to create argocd static user configs", "ArgocdUser", argocduser.Name, "role", "sync")

		return err
	}

	err = r.ReconcileArgoUsersGroup(ctx, argocduser, "sync", argocduser.Spec.Sync.Users)
	if err != nil {
		logger.Error(err, "Failed to update OpenShift groups for Argocduser", "ArgocdUser", argocduser.Name, "role", "sync")

		return err
	}

	return nil
}

// reportUndeclaredGroupMembers logs and records an Event for the members of the
// Group that the ArgocdUser does not declare: as pruned when membership is
// authoritative, as drift that is kept otherwise. It does nothing when there
// are no such members.
func (r *ArgocdUserReconciler) reportUndeclaredGroupMembers(
	logger logr.Logger, argocduser *argocduserv1alpha1.ArgocdUser,
	roleName, groupName string, undeclaredUsers []string, authoritative bool,
) {
	if len(undeclaredUsers) == 0 {
		return
	}

	if authoritative {
		logger.Info("Removing members that the ArgocdUser does not declare",
			"Group", groupName, "prunedCount", len(undeclaredUsers), "pruned", undeclaredUsers)
		r.eventf(argocduser, corev1.EventTypeNormal, "GroupMembersPruned",
			"Removed %d undeclared member(s) from Group %s: %s",
			len(undeclaredUsers), groupName, summarizeUsers(undeclaredUsers, eventUserSampleSize))

		return
	}

	logger.Info("Group holds members the ArgocdUser does not declare; "+
		"keeping them because group membership is not authoritative here",
		"Group", groupName, "undeclaredCount", len(undeclaredUsers), "undeclared", undeclaredUsers)
	r.eventf(argocduser, corev1.EventTypeWarning, "UndeclaredGroupMembers",
		"Group %s holds %d member(s) this ArgocdUser does not declare: %s. "+
			"They keep the %s role until %s=true or the %s annotation is set.",
		groupName, len(undeclaredUsers), summarizeUsers(undeclaredUsers, eventUserSampleSize),
		roleName, groupMembershipAuthoritativeEnv, GroupMembershipAuthoritativeAnnotation)
}

// cleanupResources removes everything the operator made for a deleted
// ArgocdUser: its AppProject, its static users and, when membership is
// authoritative, its Groups.
func (r *ArgocdUserReconciler) cleanupResources(ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser) error {
	logger := log.FromContext(ctx)
	name := argocduser.Name

	// 1. Delete AppProject
	err := r.deleteAppProject(ctx, name)
	if err != nil {
		return err
	}

	// 2. Remove ConfigMap entries
	err = r.removeConfigMapEntries(ctx, name)
	if err != nil {
		return err
	}

	// 3. Remove Secret entries
	err = r.removeSecretEntries(ctx, name)
	if err != nil {
		return err
	}

	// 4. Delete Groups (only when this operator exclusively owns them)
	err = r.deleteGroups(ctx, argocduser)
	if err != nil {
		return err
	}

	logger.Info("Successfully cleaned up all resources", "ArgocdUser", name)

	return nil
}

// deleteGroups removes the OpenShift Groups backing a deleted ArgocdUser.
//
// Only safe when the operator owns Group membership outright: with merged
// membership a Group can hold people this ArgocdUser never declared, and
// deleting it would revoke access the operator never granted. So this is a
// no-op unless membership is authoritative for this ArgocdUser, which is also
// why the Groups have historically been left behind.
func (r *ArgocdUserReconciler) deleteGroups(ctx context.Context, argocduser *argocduserv1alpha1.ArgocdUser) error {
	logger := log.FromContext(ctx)
	name := argocduser.Name

	if !r.GroupCRDInstalled {
		logger.Info("Group CRD not registered in scheme, skipping group cleanup")

		return nil
	}

	if !groupMembershipAuthoritativeFor(argocduser.Annotations, r.GroupMembershipAuthoritative) {
		logger.Info("Leaving Groups in place because group membership is not authoritative here", "ArgocdUser", name)

		return nil
	}

	for _, roleName := range groupRoles {
		groupName := name + "-" + roleName

		group := &userv1.Group{Name: groupName}

		err := r.Delete(ctx, group)
		if err != nil {
			if errors.IsNotFound(err) {
				continue
			}

			logger.Error(err, "Failed to delete Group", "Group", groupName)

			return fmt.Errorf("delete Group %s: %w", groupName, err)
		}

		undeclaredGroupMembers.DeleteLabelValues(name, roleName, groupName)
		logger.Info("Removed Group", "Group", groupName)
	}

	return nil
}

// deleteAppProject deletes the AppProject of a deleted ArgocdUser, if it exists.
func (r *ArgocdUserReconciler) deleteAppProject(ctx context.Context, name string) error {
	logger := log.FromContext(ctx)
	appProj := &argov1alpha1.AppProject{}

	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: UserArgocdNS}, appProj)
	if err != nil {
		if errors.IsNotFound(err) {
			// AppProj doesn't exist, nothing to clean up
			return nil
		}

		return fmt.Errorf("get AppProject %s: %w", name, err)
	}
	// Already being deleted, nothing to do
	if !appProj.DeletionTimestamp.IsZero() {
		logger.Info("AppProject already being deleted", "AppProject", name)

		return nil
	}

	err = r.Delete(ctx, appProj)
	if err != nil {
		if errors.IsNotFound(err) {
			// Deleted between Get and Delete - that's fine
			return nil
		}

		logger.Error(err, "Failed to remove AppProject", "AppProject", name)

		return fmt.Errorf("delete AppProject %s: %w", name, err)
	}

	logger.Info("Removed AppProject", "AppProject", name)

	return nil
}

// removeConfigMapEntries removes the static CI accounts of a deleted ArgocdUser
// from the argocd-cm ConfigMap.
//
//nolint:dupl // same steps as removeSecretEntries on a ConfigMap; the value types differ
func (r *ArgocdUserReconciler) removeConfigMapEntries(ctx context.Context, name string) error {
	logger := log.FromContext(ctx)
	configMap := &corev1.ConfigMap{}

	err := r.Get(ctx, types.NamespacedName{Name: userArgocdStaticUserCM, Namespace: UserArgocdNS}, configMap)
	if err != nil {
		if errors.IsNotFound(err) {
			// ConfigMap doesn't exist, nothing to clean up
			return nil
		}

		return fmt.Errorf("get ConfigMap %s: %w", userArgocdStaticUserCM, err)
	}

	patch := client.MergeFrom(configMap.DeepCopy())
	// Delete admin, view and sync accounts
	delete(configMap.Data, "accounts."+name+"-admin-ci")
	delete(configMap.Data, "accounts."+name+"-view-ci")
	delete(configMap.Data, "accounts."+name+"-sync-ci")

	err = r.Patch(ctx, configMap, patch)
	if err != nil {
		logger.Error(err, "Failed to remove accounts from ConfigMap", "ArgocdUser", name)

		return fmt.Errorf("patch ConfigMap %s: %w", userArgocdStaticUserCM, err)
	}

	logger.Info("Removed accounts from ConfigMap", "ArgocdUser", name)

	return nil
}

// removeSecretEntries removes the static CI password hashes of a deleted
// ArgocdUser from the argocd-secret Secret.
//
//nolint:dupl // same steps as removeConfigMapEntries on a Secret; the value types differ
func (r *ArgocdUserReconciler) removeSecretEntries(ctx context.Context, name string) error {
	logger := log.FromContext(ctx)
	secret := &corev1.Secret{}

	err := r.Get(ctx, types.NamespacedName{Name: userArgocdSecret, Namespace: UserArgocdNS}, secret)
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("get Secret %s: %w", userArgocdSecret, err)
	}

	secretPatch := client.MergeFrom(secret.DeepCopy())
	delete(secret.Data, "accounts."+name+"-admin-ci.password")
	delete(secret.Data, "accounts."+name+"-view-ci.password")
	delete(secret.Data, "accounts."+name+"-sync-ci.password")

	err = r.Patch(ctx, secret, secretPatch)
	if err != nil {
		logger.Error(err, "Failed to remove passwords from Secret", "ArgocdUser", name)

		return fmt.Errorf("patch Secret %s: %w", userArgocdSecret, err)
	}

	logger.Info("Removed passwords from Secret", "ArgocdUser", name)

	return nil
}

// enqueueAllArgocdUsers returns a map function that enqueues every ArgocdUser
// when the watched object is the one called name in UserArgocdNS.
func (r *ArgocdUserReconciler) enqueueAllArgocdUsers(name string) handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		if obj.GetNamespace() != UserArgocdNS || obj.GetName() != name {
			return nil
		}

		argocdUserList := &argocduserv1alpha1.ArgocdUserList{}

		err := r.List(ctx, argocdUserList)
		if err != nil {
			return nil
		}

		requests := make([]reconcile.Request, len(argocdUserList.Items))
		for i, item := range argocdUserList.Items {
			requests[i] = reconcile.Request{
				Name: item.Name,
			}
		}

		return requests
	}
}

// argocdUserForAppProject enqueues the ArgocdUser with the same name as the
// changed AppProject, when that AppProject is in UserArgocdNS and the
// ArgocdUser exists.
func (r *ArgocdUserReconciler) argocdUserForAppProject(ctx context.Context, obj client.Object) []reconcile.Request {
	// AppProject changed - reconcile the ArgocdUser with the same name
	appProjName := obj.GetName()

	// Only watch AppProjects in the user-argocd namespace
	if obj.GetNamespace() != UserArgocdNS {
		return nil
	}

	//nolint:godox // still open: the AppProject is matched to its ArgocdUser by name, not by label
	// TODO: Update to use labels instead of extracting name
	// Check if an ArgocdUser with this name exists
	argocdUser := &argocduserv1alpha1.ArgocdUser{}

	err := r.Get(ctx, types.NamespacedName{Name: appProjName}, argocdUser)
	if err != nil {
		// ArgocdUser doesn't exist - this AppProject is not managed by an ArgocdUser
		return nil
	}

	// Reconcile the corresponding ArgocdUser
	return []reconcile.Request{{
		Name: appProjName,
	}}
}

// argocdUserForGroup enqueues the ArgocdUser that owns the changed Group, found
// from the Group's name: <argocduser-name>-admin, -view or -sync.
func argocdUserForGroup(_ context.Context, obj client.Object) []reconcile.Request {
	//nolint:godox // still open: the Group is matched to its ArgocdUser by name suffix, not by label
	// TODO: Update to use labels instead of extracting name with suffix

	// Check if this Group is managed by an ArgocdUser
	// Group naming: <argocduser-name>-admin, <argocduser-name>-view or <argocduser-name>-sync
	groupName := obj.GetName()

	// Extract ArgocdUser name from Group name
	var argocduserName string
	if before, ok := strings.CutSuffix(groupName, "-admin"); ok {
		argocduserName = before
	} else if before, ok := strings.CutSuffix(groupName, "-view"); ok {
		argocduserName = before
	} else if before, ok := strings.CutSuffix(groupName, "-sync"); ok {
		argocduserName = before
	} else {
		// Not a Group we manage
		return nil
	}

	// Reconcile the corresponding ArgocdUser
	return []reconcile.Request{{
		Name: argocduserName,
	}}
}
