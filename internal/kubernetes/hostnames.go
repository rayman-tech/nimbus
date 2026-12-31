package kubernetes

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"nimbus/internal/config"
	"nimbus/internal/utils"
)

func GenerateRandomChars() (string, error) {
	const numBytes = 8
	randBytes := make([]byte, numBytes)
	_, err := rand.Read(randBytes)
	if err != nil {
		return "", fmt.Errorf("generating random chars: %w", err)
	}
	return hex.EncodeToString(randBytes), nil
}

// Clients with fixed OAuth redirect formats can migrate independently.
func previewDomain(cfg config.Config, namespace, branch string) string {
	if branch == "" || utils.IsMainBranch(branch) {
		return ""
	}
	for _, project := range cfg.LegacyPreviewProjects {
		if namespace == utils.GetSanitizedNamespace(strings.TrimSpace(project), branch) {
			return ""
		}
	}
	return cfg.PreviewDomain
}

func previewHostname(namespace, service, domain, legacyDomain string, existing *string) (string, error) {
	// Reuse the random component when moving a legacy hostname. A retry after
	// partial reconciliation must produce the same certificate and callback URL.
	var suffix string
	if existing != nil && *existing != "" {
		label, ok := strings.CutSuffix(*existing, "."+legacyDomain)
		if !ok || len(label) != 16 {
			return *existing, nil
		}
		if _, err := hex.DecodeString(label); err != nil {
			return *existing, nil
		}
		suffix = strings.ToLower(label)
	} else {
		var err error
		suffix, err = GenerateRandomChars()
		if err != nil {
			return "", err
		}
	}
	prefix := namespace
	if service != "web" && service != "server" {
		prefix += "-" + service
	}
	// Namespace names are already DNS labels. Keep the result to one DNS label.
	const limit = 63 - 1 - 12
	if len(prefix) > limit {
		prefix = strings.TrimRight(prefix[:limit], "-")
	}
	return prefix + "-" + suffix[:12] + "." + domain, nil
}
