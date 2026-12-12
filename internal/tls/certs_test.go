package tls

import (
	"path/filepath"
	"testing"
)

func TestEnsureCAAndServerCert(t *testing.T) {
	dir := t.TempDir()
	ca, caKey := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	crt, key := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	changed, err := EnsureCA(ca, caKey, "test")
	if err != nil || !changed {
		t.Fatalf("EnsureCA: %v %v", changed, err)
	}
	changed, err = EnsureCA(ca, caKey, "test")
	if err != nil || changed {
		t.Fatalf("EnsureCA second run: %v %v", changed, err)
	}
	hosts := []string{"nas", "nas.local", "127.0.0.1", "192.168.1.10"}
	changed, err = EnsureServerCert(crt, key, ca, caKey, hosts, false)
	if err != nil || !changed {
		t.Fatalf("EnsureServerCert: %v %v", changed, err)
	}
	info, err := Describe(crt)
	if err != nil {
		t.Fatal(err)
	}
	if !info.SelfCA || len(info.DNSNames) != 2 || len(info.IPs) != 2 {
		t.Fatalf("unexpected info %+v", info)
	}
	// unchanged hosts: no reissue
	changed, err = EnsureServerCert(crt, key, ca, caKey, hosts, false)
	if err != nil || changed {
		t.Fatalf("reissued unnecessarily: %v %v", changed, err)
	}
	// new host: reissue
	changed, err = EnsureServerCert(crt, key, ca, caKey, append(hosts, "10.0.0.5"), false)
	if err != nil || !changed {
		t.Fatalf("expected reissue: %v %v", changed, err)
	}
}
