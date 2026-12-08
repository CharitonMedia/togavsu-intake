package intake

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func files(t *testing.T) map[string][]byte {
	t.Helper()
	f, err := modulekit.ReadDir("package")
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != len(embedded) {
		t.Fatalf("the package directory has %d files and the embedded package %d", len(f), len(embedded))
	}
	for k, v := range f {
		if string(embedded[k]) != string(v) {
			t.Fatalf("embedded %s differs from the package directory", k)
		}
	}
	return f
}

func installable(t *testing.T) (map[string][]byte, []modulekit.Held) {
	t.Helper()
	ip, err := modulekit.Installable(files(t))
	if err != nil {
		t.Fatalf("package/pending.yaml doesn't cover every refusal of the pinned core: %v", err)
	}
	return ip.Files, ip.Held
}

func TestPackageCheck(t *testing.T) {
	f := files(t)
	out, held := installable(t)
	if _, ok := out[modulekit.PendingFile]; ok {
		t.Fatal("the installable package ships pending.yaml")
	}
	if refs := modulekit.CheckAll(out); len(refs) != 0 {
		t.Fatalf("the installable package is refused: %v", refs)
	}
	pkg, ms, err := modulekit.Check(out)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Manifest.ID != ID || pkg.Manifest.Version != Version || len(ms) != 18 {
		t.Fatalf("checked %s %s with %d migrations", pkg.Manifest.ID, pkg.Manifest.Version, len(ms))
	}
	entries, err := modulekit.ParsePending(f[modulekit.PendingFile])
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range modulekit.Unused(entries, held) {
		t.Errorf("pending %s (%s) holds nothing back: the core accepts it; delete its entry in package/pending.yaml", e.Part(), e.Core)
	}
}

func TestBuildSignVerify(t *testing.T) {
	f, _ := installable(t)
	raw, err := modulekit.Archive(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, ms, err := modulekit.CheckPackage(raw); err != nil || len(ms) != 18 {
		t.Fatalf("check package: %d migrations, %v", len(ms), err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := modulekit.Build(priv, f)
	if err != nil {
		t.Fatal(err)
	}
	v, ms, err := modulekit.VerifyFile(signed, []modulekit.TrustedKey{modulekit.Trust(pub)})
	if err != nil || v.ModuleID != ID || len(ms) != 18 {
		t.Fatalf("verify: %s %d %v", v.ModuleID, len(ms), err)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if _, _, err := modulekit.VerifyFile(signed, []modulekit.TrustedKey{modulekit.Trust(other)}); modulekit.Code(err) != modulekit.CodeUnsigned {
		t.Fatalf("untrusted signer: %q %v", modulekit.Code(err), err)
	}
}

func TestCheckSource(t *testing.T) {
	if err := modulekit.CheckSource("."); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := "package m\n\nimport \"os\"\n\nfunc f() string { return os.Getenv(\"X\") }\n"
	if err := os.WriteFile(filepath.Join(dir, "m.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if modulekit.CheckSource(dir) == nil {
		t.Fatal("the check passed an environment read")
	}
	if !strings.Contains(modulekit.CheckSource(dir).Error(), "os.Getenv") && modulekit.CheckSource(dir) == nil {
		t.Fatal("the environment read was not reported")
	}
}
