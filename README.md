<p align="center">
  <img src="docs/banner.svg" alt="ArgoCD Complementary Operator: teams, users and projects for Argo CD, from one ArgocdUser and a few namespace labels" width="100%">
</p>

<p align="center">
    <img alt="GitHub Workflow Status" src="https://img.shields.io/github/actions/workflow/status/snapp-incubator/argocd-complementary-operator/ci.yml?logo=github&style=for-the-badge">
    <img alt="GitHub repo size" src="https://img.shields.io/github/repo-size/snapp-incubator/argocd-complementary-operator?logo=github&style=for-the-badge">
    <img alt="GitHub tag (with filter)" src="https://img.shields.io/github/v/tag/snapp-incubator/argocd-complementary-operator?style=for-the-badge&logo=git">
    <img alt="GitHub go.mod Go version (subdirectory of monorepo)" src="https://img.shields.io/github/go-mod/go-version/snapp-incubator/argocd-complementary-operator?style=for-the-badge&logo=go">
</p>

Add `ArgocdUser` CRD to be able to create a static ArgoCD user for each `ArgocdUser`.
Also, it creates [ArgoCD projects](https://argo-cd.readthedocs.io/en/stable/user-guide/projects/) based on labels you have on the namespaces beside the users defined as `ArgocdUser`.

## Overview

This operator extends ArgoCD functionality by providing:

- **ArgocdUser CRD** - Create static ArgoCD users with admin/sync/view roles and CI credentials
- **Automatic AppProject Management** - Projects are automatically created and configured based on ArgocdUser resources
- **Namespace-based Configuration** - Use labels on namespaces to define project destinations and application sources
- **RBAC Integration** - Automatic ClusterRole and ClusterRoleBinding creation for user access control
- **OpenShift Group Support** - Automatic Group management on OpenShift clusters (skipped on vanilla Kubernetes)
- **Cleanup on Deletion** - Finalizer-based cleanup ensures all related resources are removed when an ArgocdUser is deleted

## Architecture

<p align="center">
  <img src="docs/architecture.svg" alt="ArgocdUser resources, namespace labels and environment variables feed two controllers, which manage the AppProject, the static CI accounts in argocd-cm and argocd-secret, OpenShift Groups and RBAC; Argo CD uses them" width="100%">
</p>

The operator consists of two controllers:

### ArgocdUser Controller

Watches `ArgocdUser` resources and manages:

| Resource | Description |
|----------|-------------|
| **AppProject** | ArgoCD project with roles, policies, destinations, and source repos |
| **ConfigMap** (`argocd-cm`) | Static user account entries |
| **Secret** (`argocd-secret`) | Hashed passwords for CI users |
| **ClusterRole** | RBAC rules allowing users to view/edit their ArgocdUser |
| **ClusterRoleBinding** | Binds admin users to the ClusterRole |
| **Group** (OpenShift only) | OpenShift groups for admin, sync and view users |

### Namespace Controller

Watches Namespaces and updates AppProject configurations:

| Label | Description |
|-------|-------------|
| `argocd.snappcloud.io/appproj` | Adds namespace as a deployment destination for the specified project(s) |
| `argocd.snappcloud.io/source` | Allows ArgoCD Applications to be created in this namespace for the project |

## How it Works

### ArgoCD Projects

Each ArgoCD project maps to a team. Label namespaces to configure project destinations:

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: my-app-namespace
  labels:
    argocd.snappcloud.io/appproj: team-a.team-b  # Projects team-a and team-b can deploy here
```

Which means ArgoCD projects `team-a` and `team-b` can deploy resources into namespace `my-app-namespace`. When the namespace is deleted, or its deletion starts, the operator removes it from the destinations and source namespaces of these projects. Also, there are some cases in which you want to create ArgoCD applications by submitting them from the CLI instead of using the UI. For these cases, you can use [`ApplicationSet`](https://argo-cd.readthedocs.io/en/stable/user-guide/application-set/), or you can use your team namespace.

To allow creating ArgoCD Applications in a namespace (instead of `user-argocd`):

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: team-a-apps
  labels:
    argocd.snappcloud.io/appproj: team-a
    argocd.snappcloud.io/source: team-a  # Applications can be created here
```

#### Cluster-scoped resources

By default a project may deploy no cluster-scoped resource: the operator creates it with `clusterResourceBlacklist: [{group: "*", kind: "*"}]`. A team in `CLUSTER_ADMIN_TEAMS` gets `clusterResourceWhitelist: [{group: "*", kind: "*"}]` instead.

To let one team deploy a few cluster-scoped resources, list them in its `ArgocdUser`. The operator makes that list the project's `clusterResourceWhitelist` and removes the blacklist, on create and on every reconcile. `name` is a glob on the resource name (Argo CD v3.3 or later; older versions ignore it and match every name):

```yaml
apiVersion: argocd.snappcloud.io/v1alpha1
kind: ArgocdUser
metadata:
  name: team-a
spec:
  clusterResourceWhitelist:
    - group: apiextensions.k8s.io
      kind: CustomResourceDefinition
      name: "*.example.io"  # only the CRDs of example.io
```

When the list is empty, the operator does not touch the project's cluster resource rules after it creates the project, so rules set by hand stay. The list has no effect for a team in `CLUSTER_ADMIN_TEAMS`.

The operator never writes back fields it does not manage: it patches only destinations, source namespaces, roles, source repositories and, when set, the cluster resource rules. So a field that the vendored Argo CD types do not know, such as `name` on a cluster resource rule, survives a reconcile.

### ArgoCD Users

Create an `ArgocdUser` to set up a team with admin, sync and view roles:

```yaml
apiVersion: argocd.snappcloud.io/v1alpha1
kind: ArgocdUser
metadata:
  name: team-a
spec:
  admin:
    ciPass: "secure-ci-password-for-admin"
    users:
      - admin@example.com
      - lead@example.com
  view:
    ciPass: "secure-ci-password-for-view"
    users:
      - dev1@example.com
      - dev2@example.com
  sync:
    ciPass: "secure-ci-password-for-sync"
    users:
      - dev3@example.com
```

This creates:

1. **AppProject** `team-a` with:
   - Admin role: full access to applications, repositories, and exec
   - View role: read-only access to applications, repositories, and logs
   - Sync role: view access plus the ability to trigger application syncs
     (read-only + `applications, sync`), without the repo/exec rights of admin
   - Destinations from labeled namespaces
   - Source namespaces from labeled namespaces

2. **Static users** in ArgoCD:
   - `team-a-admin-ci` - for CI/CD pipelines with admin access
   - `team-a-view-ci` - for CI/CD pipelines with view access
   - `team-a-sync-ci` - for CI/CD pipelines that need to trigger syncs

3. **RBAC resources**:
   - ClusterRole allowing access to the ArgocdUser resource
   - ClusterRoleBinding for admin users

4. **OpenShift Groups** (if running on OpenShift):
   - `team-a-admin` - contains admin users
   - `team-a-view` - contains view users
   - `team-a-sync` - contains sync users

### Group membership

The AppProject roles are bound to those OpenShift Groups, so a Group's members
are the people who actually hold the role — removing a name from the
`ArgocdUser` spec is not by itself a revocation.

By default membership is **merged**: declared users are added, and members added
out-of-band (`oc adm groups add-users`, a Group predating the CR, a name deleted
from the spec after the fact) stay. Those extras are reported rather than
removed:

- a log line on every reconcile of the owning `ArgocdUser`
- an `UndeclaredGroupMembers` warning Event on the `ArgocdUser`
  (`kubectl describe argocduser team-a`)
- the `argocduser_group_undeclared_members{argocduser,role,group}` gauge

Set `GROUP_MEMBERSHIP_AUTHORITATIVE=true` to make the spec the sole source of
truth: undeclared members are pruned (a `GroupMembersPruned` Event records who),
out-of-band edits are reverted on the next reconcile — the operator watches the
Groups — and the Groups are deleted with their `ArgocdUser`.

Because that env var applies to every project on the cluster at once, a single
`ArgocdUser` can override it in either direction:

```yaml
metadata:
  annotations:
    argocd.snappcloud.io/authoritative-groups: "true"
```

So one project can be tightened while the rest of the cluster keeps merging, or
one project exempted on a cluster that is otherwise strict. An absent or
unparseable annotation falls back to the env var.

Roll it out project by project, and only once the gauge shows a project's
declarations match reality. The same Groups are often referenced by namespace
`RoleBinding`s, so pruning can revoke `oc`/`kubectl` access as well as the
ArgoCD role.

### Cleanup

When an `ArgocdUser` is deleted, the operator automatically cleans up:

- The associated AppProject
- ConfigMap entries for static users
- Secret entries for passwords
- ClusterRole and ClusterRoleBinding (via OwnerReferences)
- OpenShift Groups (only when `GROUP_MEMBERSHIP_AUTHORITATIVE=true`; otherwise
  they are left behind, since a merged Group may hold members this operator
  never granted)

## Configuration

### Environment Variables

| Variable | Description |
|----------|-------------|
| `PUBLIC_REPOS` | Comma-separated list of public repositories available to all projects |
| `CLUSTER_ADMIN_TEAMS` | Comma-separated list of teams with cluster-admin privileges |
| `USER_ARGOCD_NAMESPACE` | Namespace holding the managed AppProjects and the argocd static-user ConfigMap/Secret. Also scopes the manager's Secret/ConfigMap informer caches. Defaults to `user-argocd`. |
| `GROUP_MEMBERSHIP_AUTHORITATIVE` | Cluster-wide default for whether the `ArgocdUser` spec is the sole source of truth for its OpenShift Groups: prunes undeclared members and deletes the Groups on cleanup. Defaults to `false`, which merges membership and only reports drift. Overridable per project with the `argocd.snappcloud.io/authoritative-groups` annotation. See [Group membership](#group-membership). |

### Leader election

The manager runs with `--leader-elect`. Its timing uses OpenShift's defaults, so a leader survives an API server that does not answer for up to a minute; the controller-runtime defaults gave up after one renewal that hung for ten seconds and restarted the pod. A rollout hands the lease over at once, because the manager releases it when it stops.

| Flag | Default | Description |
|------|---------|-------------|
| `--leader-elect-lease-duration` | `137s` | How long a candidate waits before it takes over a lease that was not renewed |
| `--leader-elect-renew-deadline` | `107s` | How long the leader keeps trying to renew its lease before it gives up and exits |
| `--leader-elect-retry-period` | `26s` | How long the leader election clients wait between two attempts |

## Instructions

### Development

```bash
make generate    # Update generated code
make manifests   # Generate CRD manifests
make test        # Run tests
make lint        # Run linter
```

### Build

```bash
export IMG=ghcr.io/your-repo/argocd-complementary-operator:latest

make build         # Build binary locally
make docker-build  # Build Docker image
make docker-push   # Push to registry
```

### Deploy

```bash
make run      # Run locally (for development)
make install  # Install CRDs
make deploy   # Deploy to Kubernetes (CRD included)
```

`config/default` includes the `ArgocdUser` CRD, so a GitOps tool that deploys that directory (for example an Argo CD Application on `config/default`) also upgrades the CRD with each release. The CRD has `argocd.argoproj.io/sync-options: Delete=false`: Argo CD never deletes it, because deleting the CRD deletes every `ArgocdUser`.

### Clean up

```bash
make undeploy # delete resouces in k8s.
```

## Metrics

|                     Metric                     | Notes                                                                                                                                                                                                                                  |
| :--------------------------------------------: | :------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
|      `controller_runtime_active_workers`       | Number of currently used workers per controller                                                                                                                                                                                        |
| `controller_runtime_max_concurrent_reconciles` | Maximum number of concurrent reconciles per controller                                                                                                                                                                                 |
|  `controller_runtime_reconcile_errors_total`   | Total number of reconciliation errors per controller                                                                                                                                                                                   |
|  `controller_runtime_reconcile_time_seconds`   | Length of time per reconciliation per controller                                                                                                                                                                                       |
|      `controller_runtime_reconcile_total`      | Total number of reconciliations per controller                                                                                                                                                                                         |
|     `rest_client_request_latency_seconds`      | Request latency in seconds. Broken down by verb and URL.                                                                                                                                                                               |
|          `rest_client_requests_total`          | Number of HTTP requests, partitioned by status code, method, and host.                                                                                                                                                                 |
|             `workqueue_adds_total`             | Total number of adds handled by workqueue                                                                                                                                                                                              |
|               `workqueue_depth`                | Current depth of workqueue                                                                                                                                                                                                             |
| `workqueue_longest_running_processor_seconds`  | How many seconds has the longest running processor for workqueue been running.                                                                                                                                                         |
|       `workqueue_queue_duration_seconds`       | How long in seconds an item stays in workqueue before being requested                                                                                                                                                                  |
|           `workqueue_retries_total`            | Total number of retries handled by workqueue                                                                                                                                                                                           |
|      `workqueue_unfinished_work_seconds`       | How many seconds of work has been done that is in progress and hasn't been observed by `work_duration`. Large values indicate stuck threads. One can deduce the number of stuck threads by observing the rate at which this increases. |
|       `workqueue_work_duration_seconds`        | How long in seconds processing an item from workqueue takes.                                                                                                                                                                           |

## Security

### Reporting Security Vulnerabilities

If you find a security vulnerability or any security related issues, please DO NOT file a public issue. Instead, send your report privately to <cloud@snapp.cab>. Security reports are greatly appreciated and we will publicly thank you for it.

## License

Apache-2.0 License, see [LICENSE](LICENSE).
