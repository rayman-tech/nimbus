package kubernetes

import (
	"bytes"
	"context"
	"fmt"

	"nimbus/internal/config"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

func GetSecret(ctx context.Context, namespace string) (*corev1.Secret, error) {
	client := getClient().CoreV1().Secrets(namespace)
	secret, err := client.Get(ctx, fmt.Sprintf("%s-env", namespace), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return secret, nil
}

func GetSecretValues(ctx context.Context, namespace string) (map[string]string, error) {
	secret, err := GetSecret(ctx, namespace)
	if err != nil {
		if errors.IsNotFound(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	out := make(map[string]string, len(secret.Data))
	for k, v := range secret.Data {
		out[k] = string(v)
	}
	return out, nil
}

func UpdateSecret(ctx context.Context, namespace, name string, data map[string]string) error {
	client := getClient().CoreV1().Secrets(namespace)
	secret, err := client.Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		_, err = client.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
			StringData: data,
			Type:       corev1.SecretTypeOpaque,
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}

	// replace the existing data entirely so removed keys are deleted
	newData := make(map[string][]byte)
	for k, v := range data {
		newData[k] = []byte(v)
	}

	secret.Data = newData
	secret.StringData = nil
	secret.Type = corev1.SecretTypeOpaque

	_, err = client.Update(ctx, secret, metav1.UpdateOptions{})
	return err
}

func SeedProjectSecret(ctx context.Context, namespace, name string, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	_, err := getClient().CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Type:       corev1.SecretTypeOpaque,
		StringData: values,
	}, metav1.CreateOptions{})
	if errors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func syncRegistryPullSecret(ctx context.Context, namespace string, cfg *config.Config) error {
	name := cfg.RegistryPullSecret
	if name == "" {
		return nil
	}
	secrets := getClient().CoreV1().Secrets(namespace)
	err := retry.OnError(retry.DefaultRetry, func(err error) bool {
		return errors.IsConflict(err) || errors.IsAlreadyExists(err)
	}, func() error {
		current, getErr := secrets.Get(ctx, name, metav1.GetOptions{})
		if getErr != nil && !errors.IsNotFound(getErr) {
			return getErr
		}
		source, err := getClient().CoreV1().Secrets(cfg.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("getting registry pull secret %s/%s: %w", cfg.Namespace, name, err)
		}
		data := source.Data[corev1.DockerConfigJsonKey]
		if source.Type != corev1.SecretTypeDockerConfigJson || len(data) == 0 {
			return fmt.Errorf("registry pull secret %s/%s must contain a Docker config", cfg.Namespace, name)
		}
		if errors.IsNotFound(getErr) {
			_, err = secrets.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{managedBy: "nimbus"}},
				Type:       corev1.SecretTypeDockerConfigJson,
				Data:       map[string][]byte{corev1.DockerConfigJsonKey: data},
			}, metav1.CreateOptions{})
			return err
		}
		if current.Type != corev1.SecretTypeDockerConfigJson || current.Labels[managedBy] != "nimbus" {
			return fmt.Errorf("secret %s/%s is not a Nimbus-owned pull secret", namespace, name)
		}
		if bytes.Equal(current.Data[corev1.DockerConfigJsonKey], data) {
			return nil
		}
		current.Data = map[string][]byte{corev1.DockerConfigJsonKey: data}
		_, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("syncing registry pull secret in %s: %w", namespace, err)
	}
	return nil
}
