package provisioner

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"git.msng.to/teekennedy/k8s-homelab/invites/invite"
)

// Config is the provisioner's config file.
type Config struct {
	// Origin is the web service's origin, e.g. https://invites.example.com.
	Origin        string          `json:"origin"`
	Signers       []invite.Signer `json:"signers"`
	Groups        []invite.Group  `json:"groups"`
	ReservedNames []string        `json:"reservedNames"`
	// ReservedNamesFile optionally lists more reserved names, one per line. It
	// can be missing, and is read again for each new user.
	ReservedNamesFile string `json:"reservedNamesFile"`
	LLDAPURL          string `json:"lldapUrl"`
	Namespace         string `json:"namespace"`
	ConfigMap         string `json:"configMap"`
	JobPrefix         string `json:"jobPrefix"`
}

// LoadConfig reads the config file. Unknown fields are errors, so that a typo
// can't silently turn off a rule.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // The path comes from our own flag.
	if err != nil {
		return Config{}, fmt.Errorf("reading config: %w", err)
	}
	var c Config
	if err := decode(bytes.NewReader(raw), &c); err != nil {
		return Config{}, fmt.Errorf("decoding config: %w", err)
	}
	for name, value := range map[string]string{
		"lldapUrl": c.LLDAPURL, "namespace": c.Namespace, "configMap": c.ConfigMap, "jobPrefix": c.JobPrefix,
	} {
		if value == "" {
			return Config{}, fmt.Errorf("config: %s is required", name)
		}
	}
	if len(c.ReservedNames) == 0 {
		return Config{}, errors.New("config: reservedNames is required")
	}
	return c, nil
}

// Reserved returns every reserved username.
func (c Config) Reserved() ([]string, error) {
	names := append([]string{}, c.ReservedNames...)
	if c.ReservedNamesFile == "" {
		return names, nil
	}
	raw, err := os.ReadFile(c.ReservedNamesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return names, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading reserved names: %w", err)
	}
	return append(names, strings.Fields(string(raw))...), nil
}
