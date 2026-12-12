// Package tls generates and inspects the self-signed CA and server
// certificate used by the web UI and slapd.
package tls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	stdtls "crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"simplenas/internal/sysutil"
)

// Info describes a certificate for the UI.
type Info struct {
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	DNSNames  []string  `json:"dns_names"`
	IPs       []string  `json:"ips"`
	SelfCA    bool      `json:"own_ca"`
	Serial    string    `json:"serial"`
}

func newSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 127)
	return rand.Int(rand.Reader, limit)
}

func writePEM(path string, typ string, der []byte, mode os.FileMode) error {
	return sysutil.WriteFileAtomic(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}

// EnsureCA creates a CA key pair when missing.
func EnsureCA(certPath, keyPath, name string) (changed bool, err error) {
	if sysutil.FileExists(certPath) && sysutil.FileExists(keyPath) {
		return false, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, err
	}
	serial, err := newSerial()
	if err != nil {
		return false, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: name + " CA", Organization: []string{"SimpleNAS"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return false, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		return false, err
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return false, err
	}
	if err := writePEM(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func loadCA(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cpem, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, err
	}
	kpem, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	cb, _ := pem.Decode(cpem)
	kb, _ := pem.Decode(kpem)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("invalid CA PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return cert, key, nil
}

// DefaultHosts returns the names and addresses the server certificate
// should cover: hostname variants, localhost and all non-loopback IPs.
func DefaultHosts() []string {
	set := map[string]bool{"localhost": true, "127.0.0.1": true}
	if h, err := os.Hostname(); err == nil && h != "" {
		set[h] = true
		short := strings.Split(h, ".")[0]
		set[short] = true
		set[short+".local"] = true
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagUp == 0 {
				continue
			}
			if strings.HasPrefix(ifc.Name, "docker") || strings.HasPrefix(ifc.Name, "br-") || strings.HasPrefix(ifc.Name, "veth") {
				continue
			}
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
					set[ipn.IP.String()] = true
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// EnsureServerCert issues a server certificate from the CA when missing,
// expiring soon or not covering all hosts. Returns true when (re)issued.
func EnsureServerCert(certPath, keyPath, caCert, caKey string, hosts []string, force bool) (bool, error) {
	if !force && sysutil.FileExists(certPath) && sysutil.FileExists(keyPath) {
		info, err := Describe(certPath)
		if err == nil && time.Until(info.NotAfter) > 30*24*time.Hour && covers(info, hosts) {
			return false, nil
		}
		if err == nil && !info.SelfCA {
			// user-provided certificate: never overwrite automatically
			return false, nil
		}
	}
	ca, key, err := loadCA(caCert, caKey)
	if err != nil {
		return false, fmt.Errorf("load CA: %w", err)
	}
	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, err
	}
	serial, err := newSerial()
	if err != nil {
		return false, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: primaryHost(hosts), Organization: []string{"SimpleNAS"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 820),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &srvKey.PublicKey, key)
	if err != nil {
		return false, err
	}
	keyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return false, err
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return false, err
	}
	if err := writePEM(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func primaryHost(hosts []string) string {
	for _, h := range hosts {
		if net.ParseIP(h) == nil && h != "localhost" && !strings.HasSuffix(h, ".local") {
			return h
		}
	}
	if len(hosts) > 0 {
		return hosts[0]
	}
	return "simplenas"
}

func covers(info *Info, hosts []string) bool {
	have := map[string]bool{}
	for _, d := range info.DNSNames {
		have[d] = true
	}
	for _, ip := range info.IPs {
		have[ip] = true
	}
	for _, h := range hosts {
		if !have[h] {
			return false
		}
	}
	return true
}

// Describe parses a PEM certificate file.
func Describe(certPath string) (*Info, error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM certificate found")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	info := &Info{
		Subject:   cert.Subject.String(),
		Issuer:    cert.Issuer.String(),
		NotBefore: cert.NotBefore,
		NotAfter:  cert.NotAfter,
		DNSNames:  cert.DNSNames,
		Serial:    cert.SerialNumber.Text(16),
	}
	for _, ip := range cert.IPAddresses {
		info.IPs = append(info.IPs, ip.String())
	}
	info.SelfCA = strings.Contains(cert.Issuer.CommonName, "SimpleNAS") ||
		(len(cert.Issuer.Organization) > 0 && cert.Issuer.Organization[0] == "SimpleNAS")
	if info.DNSNames == nil {
		info.DNSNames = []string{}
	}
	if info.IPs == nil {
		info.IPs = []string{}
	}
	return info, nil
}

// ValidatePair checks that certificate and key PEM match.
func ValidatePair(certPEM, keyPEM []byte) error {
	_, err := stdtls.X509KeyPair(certPEM, keyPEM)
	return err
}

// Install writes a user-provided certificate/key pair.
func Install(certPath, keyPath string, certPEM, keyPEM []byte) error {
	if err := ValidatePair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("certificate and key do not match: %w", err)
	}
	if err := sysutil.WriteFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return err
	}
	return sysutil.WriteFileAtomic(certPath, certPEM, 0o644)
}
