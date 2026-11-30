package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"nimbus/internal/config"
	"nimbus/internal/database"

	"github.com/google/uuid"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func grantWorkloadAccess(c *fake.Clientset) {
	c.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
		review := action.(ktesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		namespace := review.Spec.ResourceAttributes.Namespace
		_, err := c.Tracker().Get(rbacv1.SchemeGroupVersion.WithResource("rolebindings"), namespace, workloadRoleName)
		review.Status.Allowed = err == nil
		return true, review, nil
	})
}

func TestEnsureWorkloadNamespaceProvisionsAndRotatesPullSecret(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{Namespace: "nimbus", ServiceAccount: "nimbus-sa", RegistryPullSecret: "registry-credentials"}
	project := database.Project{ID: uuid.New(), Name: "planewise-website"}
	source := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: cfg.RegistryPullSecret, Namespace: cfg.Namespace},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
	}
	c := storageClient(t, source)
	grantWorkloadAccess(c)
	ns, err := EnsureWorkloadNamespace(ctx, project, "website-restructure", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ns.Name != "planewise-website-website-restructure" ||
		ns.Labels[managedNamespaceLabel] != "true" ||
		ns.Labels[namespaceProjectKey] != project.ID.String() ||
		ns.Labels["pod-security.kubernetes.io/enforce"] != "baseline" ||
		ns.Annotations[namespaceBranchKey] != "website-restructure" {
		t.Fatalf("unexpected namespace metadata: %+v", ns.ObjectMeta)
	}
	binding, err := c.RbacV1().RoleBindings(ns.Name).Get(ctx, workloadRoleName, metav1.GetOptions{})
	if err != nil || binding.RoleRef.Name != workloadRoleName || len(binding.Subjects) != 1 ||
		binding.Subjects[0].Namespace != cfg.Namespace || binding.Subjects[0].Name != cfg.ServiceAccount {
		t.Fatalf("unexpected workload RoleBinding: %+v, %v", binding, err)
	}
	branches, err := WorkloadBranches(ctx, project)
	if err != nil || !slices.Equal(branches, []string{"website-restructure"}) {
		t.Fatalf("partially provisioned branch was not discoverable: %v, %v", branches, err)
	}
	source.Data[corev1.DockerConfigJsonKey] = []byte(`{"auths":{"registry.example.com":{}}}`)
	if _, err := c.CoreV1().Secrets(cfg.Namespace).Update(ctx, source, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureWorkloadNamespace(ctx, project, "website-restructure", cfg); err != nil {
		t.Fatal(err)
	}
	copy, err := c.CoreV1().Secrets(ns.Name).Get(ctx, source.Name, metav1.GetOptions{})
	if err != nil || copy.Type != source.Type || !slices.Equal(copy.Data[corev1.DockerConfigJsonKey], source.Data[corev1.DockerConfigJsonKey]) {
		t.Fatal("namespace pull secret was not rotated")
	}
	for _, resource := range []string{"namespaces", "rolebindings"} {
		count := 0
		for _, action := range c.Actions() {
			if action.Matches("create", resource) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s created %d times", resource, count)
		}
	}
}

func TestEnsureWorkloadNamespaceResumesBootstrap(t *testing.T) {
	ctx := context.Background()
	c := storageClient(t)
	grantWorkloadAccess(c)
	cfg := &config.Config{Namespace: "nimbus", ServiceAccount: "nimbus-sa"}
	project := database.Project{ID: uuid.New(), Name: "app"}
	fail := true
	c.PrependReactor("create", "rolebindings", func(action ktesting.Action) (bool, runtime.Object, error) {
		if fail {
			fail = false
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: rbacv1.GroupName, Resource: "rolebindings"}, workloadRoleName, fmt.Errorf("denied"))
		}
		return false, nil, nil
	})
	if _, err := EnsureWorkloadNamespace(ctx, project, "feature/test", cfg); !apierrors.IsForbidden(err) {
		t.Fatalf("expected bootstrap failure, got %v", err)
	}
	if _, err := GetNamespace(ctx, "app-feature-test"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureWorkloadNamespace(ctx, project, "feature/test", cfg); err != nil {
		t.Fatalf("bootstrap retry failed: %v", err)
	}
}

func TestWorkloadNamespaceRejectsCollidingProjectOrBranch(t *testing.T) {
	ctx := context.Background()
	c := storageClient(t)
	grantWorkloadAccess(c)
	cfg := &config.Config{Namespace: "nimbus", ServiceAccount: "nimbus-sa"}
	project := database.Project{ID: uuid.New(), Name: "app"}
	if _, err := EnsureWorkloadNamespace(ctx, project, "feature/test", cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureWorkloadNamespace(ctx, project, "feature-test", cfg); err == nil {
		t.Fatal("accepted a different branch with the same sanitized namespace")
	}
	collidingProject := database.Project{ID: uuid.New(), Name: "app-feature-test"}
	if _, err := GetWorkloadNamespaceForCleanup(ctx, collidingProject, "main"); err == nil {
		t.Fatal("allowed a different project to clean up the namespace")
	}
}

func TestWorkloadNamespacePreservesExternalMain(t *testing.T) {
	ctx := context.Background()
	external := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "app", Labels: map[string]string{managedNamespaceLabel: "true"},
	}}
	c := storageClient(t, external)
	project := database.Project{ID: uuid.New(), Name: "app"}
	cfg := &config.Config{Namespace: "nimbus", ServiceAccount: "nimbus-sa"}
	if _, err := EnsureWorkloadNamespace(ctx, project, "main", cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := GetWorkloadNamespaceForCleanup(ctx, project, "main"); err == nil {
		t.Fatal("allowed deletion of an external namespace")
	}
	for _, action := range c.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("mutated an external namespace: %+v", action)
		}
	}
}
