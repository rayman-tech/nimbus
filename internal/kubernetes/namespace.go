package kubernetes

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"nimbus/internal/config"
	"nimbus/internal/database"
	"nimbus/internal/utils"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	managedNamespaceLabel = "nimbus.prayujt.com/managed"
	namespaceProjectKey   = "nimbus.dev/project-id"
	namespaceBranchKey    = "nimbus.dev/branch"
	workloadRoleName      = "nimbus-project-workloads"
)

func GetNamespace(ctx context.Context, name string) (*corev1.Namespace, error) {
	return getClient().CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
}

func workloadNamespaceName(project database.Project, branch string) (string, error) {
	name := utils.GetSanitizedNamespace(project.Name, branch)
	if problems := validation.IsDNS1123Label(name); len(problems) > 0 {
		return "", fmt.Errorf("invalid workload namespace %q: %s", name, strings.Join(problems, "; "))
	}
	return name, nil
}

func workloadNamespaceBranch(branch string) string {
	if utils.IsMainBranch(branch) {
		return utils.DefaultBranch
	}
	return branch
}

// GetWorkloadNamespace resolves ownership before callers read or change project data.
// An absent namespace is returned as nil so cleanup can resume after deletion.
func GetWorkloadNamespace(ctx context.Context, project database.Project, branch string) (*corev1.Namespace, error) {
	name, err := workloadNamespaceName(project, branch)
	if err != nil {
		return nil, err
	}
	ns, err := GetNamespace(ctx, name)
	if errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if ns.Labels[namespaceProjectKey] == project.ID.String() && ns.Annotations[namespaceBranchKey] == workloadNamespaceBranch(branch) {
		return ns, nil
	}
	// Installations with explicitly provisioned main namespaces can keep
	// running them while they transition namespace ownership to Nimbus.
	if utils.IsMainBranch(branch) && name == project.Name && ns.Labels[managedNamespaceLabel] == "true" &&
		ns.Labels[namespaceProjectKey] == "" && ns.Annotations[namespaceBranchKey] == "" {
		return ns, nil
	}
	return nil, fmt.Errorf("namespace %q is not owned by project %q branch %q", name, project.Name, branch)
}

// EnsureWorkloadNamespace completes bootstrap on every retry, including after
// an earlier request created the namespace but failed before deploying anything.
func EnsureWorkloadNamespace(ctx context.Context, project database.Project, branch string, cfg *config.Config) (*corev1.Namespace, error) {
	ns, err := GetWorkloadNamespace(ctx, project, branch)
	if err != nil {
		return nil, err
	}
	if ns == nil {
		name, err := workloadNamespaceName(project, branch)
		if err != nil {
			return nil, err
		}
		if name == cfg.Namespace || name == "default" || strings.HasPrefix(name, "kube-") {
			return nil, fmt.Errorf("namespace %q is reserved", name)
		}
		ns, err = getClient().CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				managedNamespaceLabel:                "true",
				namespaceProjectKey:                  project.ID.String(),
				"pod-security.kubernetes.io/enforce": "baseline",
			},
			Annotations: map[string]string{
				namespaceBranchKey: workloadNamespaceBranch(branch),
			},
		}}, metav1.CreateOptions{})
		if errors.IsAlreadyExists(err) {
			ns, err = GetWorkloadNamespace(ctx, project, branch)
		}
		if err != nil {
			return nil, fmt.Errorf("creating namespace %s: %w", name, err)
		}
		if ns == nil {
			return nil, fmt.Errorf("namespace %s disappeared during creation", name)
		}
	}
	if ns.DeletionTimestamp != nil {
		return nil, fmt.Errorf("namespace %q is terminating", ns.Name)
	}
	if ns.Labels[namespaceProjectKey] == "" {
		return ns, nil
	}
	if err := ensureWorkloadBinding(ctx, ns.Name, cfg); err != nil {
		return nil, err
	}
	if err := syncRegistryPullSecret(ctx, ns.Name, cfg); err != nil {
		return nil, err
	}
	return ns, nil
}

func ensureWorkloadBinding(ctx context.Context, namespace string, cfg *config.Config) error {
	bindings := getClient().RbacV1().RoleBindings(namespace)
	desired := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: workloadRoleName, Namespace: namespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: workloadRoleName},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: cfg.ServiceAccount, Namespace: cfg.Namespace}},
	}
	binding, err := bindings.Get(ctx, desired.Name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		binding, err = bindings.Create(ctx, desired, metav1.CreateOptions{})
		if errors.IsAlreadyExists(err) {
			binding, err = bindings.Get(ctx, desired.Name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return fmt.Errorf("provisioning workload RoleBinding in %s: %w", namespace, err)
	}
	if binding.RoleRef != desired.RoleRef || !reflect.DeepEqual(binding.Subjects, desired.Subjects) {
		return fmt.Errorf("workload RoleBinding in %s has unexpected role or subjects", namespace)
	}

	// The RBAC authorizer observes RoleBinding writes asynchronously.
	err = wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 5*time.Second, true, func(ctx context.Context) (bool, error) {
		review, err := getClient().AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
				Namespace: namespace, Verb: "create", Group: "apps", Resource: "deployments",
			}},
		}, metav1.CreateOptions{})
		return err == nil && review.Status.Allowed, err
	})
	if err != nil {
		return fmt.Errorf("waiting for workload access in %s: %w", namespace, err)
	}
	return nil
}

func GetWorkloadNamespaceForCleanup(ctx context.Context, project database.Project, branch string) (*corev1.Namespace, error) {
	ns, err := GetWorkloadNamespace(ctx, project, branch)
	if err == nil && ns != nil && ns.Labels[namespaceProjectKey] == "" {
		return nil, fmt.Errorf("namespace %q is provisioned externally", ns.Name)
	}
	return ns, err
}

// WorkloadBranches includes partially provisioned namespaces that may have no
// service or volume database record yet.
func WorkloadBranches(ctx context.Context, project database.Project) ([]string, error) {
	namespaces, err := getClient().CoreV1().Namespaces().List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set{namespaceProjectKey: project.ID.String()}.String(),
	})
	if err != nil {
		return nil, err
	}
	branches := make([]string, 0, len(namespaces.Items))
	for _, namespace := range namespaces.Items {
		branch := namespace.Annotations[namespaceBranchKey]
		name, err := workloadNamespaceName(project, branch)
		if branch == "" || err != nil || name != namespace.Name {
			return nil, fmt.Errorf("namespace %q has inconsistent branch ownership", namespace.Name)
		}
		branches = append(branches, branch)
	}
	return branches, nil
}

func deleteNamespace(ctx context.Context, namespace *corev1.Namespace) error {
	if namespace == nil {
		return nil
	}
	err := getClient().CoreV1().Namespaces().Delete(ctx, namespace.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &namespace.UID},
	})
	if err != nil && !errors.IsNotFound(err) {
		return err
	}
	return nil
}
