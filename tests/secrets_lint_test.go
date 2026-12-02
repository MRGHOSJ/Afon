package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The locked decision (docs/concepts/security-model.md): Afon never
// reads the contents of Secrets you create — credentials are mounted
// by the kubelet and surface as pod events, and the only Secrets
// Afon reads are its own release records (pkg/driver/k8s/release.go,
// exempted below). This lint fails the build if a secret-reading code
// shape appears anywhere under pkg/driver, pkg/engine, or pkg/build.

// secretReadPatterns are the idiomatic ways to read Secret objects
// from the API server in this codebase: the typed client accessor,
// a dynamic-client GVR literal, and the typed list result.
var secretReadPatterns = []struct{ name, re string }{
	{"typed client accessor", `\.Secrets\s*\(`},
	{"dynamic GVR literal", `Resource:\s*"secrets"`},
	{"typed secret list", `SecretList`},
}

var secretReadRes = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(secretReadPatterns))
	for i, p := range secretReadPatterns {
		out[i] = regexp.MustCompile(p.re)
	}
	return out
}()

// secretReadFindings returns the names of every secret-read pattern
// matched in src, in pattern order (deterministic).
func secretReadFindings(src string) []string {
	var out []string
	for i, re := range secretReadRes {
		if re.MatchString(src) {
			out = append(out, secretReadPatterns[i].name)
		}
	}
	return out
}

// secretReadExempt lists files whose secret access is the sanctioned
// release-record backend: one Secret per record, Afon's own data.
var secretReadExempt = map[string]bool{
	filepath.Join("pkg", "driver", "k8s", "release.go"): true,
}

// TestNoSecretReadsInSource walks the source tree and fails on any
// secret-reading code shape outside the exempt release backend.
func TestNoSecretReadsInSource(t *testing.T) {
	roots := []string{
		filepath.Join("..", "pkg", "driver"),
		filepath.Join("..", "pkg", "engine"),
		filepath.Join("..", "pkg", "build"),
	}
	type hit struct {
		file string
		line int
		what string
	}
	var hits []hit
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel("..", path)
			if err != nil {
				return err
			}
			if secretReadExempt[filepath.Clean(rel)] {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(src)
			for i, re := range secretReadRes {
				loc := re.FindStringIndex(text)
				if loc == nil {
					continue
				}
				line := 1 + strings.Count(text[:loc[0]], "\n")
				hits = append(hits, hit{file: rel, line: line, what: secretReadPatterns[i].name})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", root, err)
		}
	}
	for _, h := range hits {
		t.Errorf("%s:%d: secret read (%s) — Afon never reads Secrets; mount by name instead (see security-model.md)",
			h.file, h.line, h.what)
	}
}

// TestSecretReadLintPlanted: the scanner must catch every planted
// read shape — a lint that cannot fail is not a lint.
func TestSecretReadLintPlanted(t *testing.T) {
	planted := []struct{ name, src string }{
		{"typed get", `sec, err := client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})`},
		{"typed list across lines", "list, err := client.CoreV1().Secrets(\n\tns,\n).List(ctx, metav1.ListOptions{})"},
		{"dynamic GVR", `var credsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}`},
		{"dynamic GVR multiline", "schema.GroupVersionResource{\n\tVersion: \"v1\",\n\tResource: \"secrets\",\n}"},
		{"typed list type", `var out []corev1.SecretList`},
	}
	for _, tc := range planted {
		t.Run(tc.name, func(t *testing.T) {
			if got := secretReadFindings(tc.src); len(got) == 0 {
				t.Fatalf("findings = %v, want the planted read flagged", got)
			}
		})
	}
}

// TestSecretReadLintNearMiss: the shapes Afon is *allowed* to contain
// — volume mounts, name references, config parsing, comments — must
// never trip the scanner.
func TestSecretReadLintNearMiss(t *testing.T) {
	benign := []struct{ name, src string }{
		{"volume mount", `vol := corev1.Volume{VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: s.RegistrySecret}}}`},
		{"env secret ref", `EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}}}}`},
		{"config reference parsing", `if strings.HasPrefix(inner, "secret.") { return Reference{Reserved: true, Name: inner[7:], Output: "secret"}, true }`},
		{"comment", `// The Runner never touches Secrets (locked decision: no Secret get/list anywhere in Afon).`},
		{"apply ordering table", `"ConfigMap": 10, "Secret": 10, "ServiceAccount": 10,`},
		{"flow key", `case "registrySecret": s.RegistrySecret = str`},
	}
	for _, tc := range benign {
		t.Run(tc.name, func(t *testing.T) {
			if got := secretReadFindings(tc.src); len(got) != 0 {
				t.Fatalf("findings = %v, want none for %s", got, tc.name)
			}
		})
	}
}

// TestSecretReadExemptExists: the exemption must point at a real file
// — a renamed release backend silently losing its exemption would be
// caught by the lint itself, but a stale exemption hides a deleted
// one.
func TestSecretReadExemptExists(t *testing.T) {
	for rel := range secretReadExempt {
		if _, err := os.Stat(filepath.Join("..", rel)); err != nil {
			t.Errorf("exempt file %s: %v", rel, err)
		}
	}
}
