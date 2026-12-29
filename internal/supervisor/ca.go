// Package supervisor is the reverse gRPC endpoint, its session fence, and
// the host certificate authority. It does not open SQLite.
package supervisor

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// ProtocolVersion is the only registration version this process accepts.
	ProtocolVersion = 1

	fileCACert     = "ca.crt"
	fileCAKey      = "ca.key"
	fileServerCert = "server.crt"
	fileServerKey  = "server.key"
	fileClientCert = "client.crt"
	fileClientKey  = "client.key"
	runtimeDirName = "runtimes"

	// authorityLifetime is the authority and broker-endpoint certificate
	// validity. It is not a generation-certificate lifetime.
	authorityLifetime = 10 * 365 * 24 * time.Hour
)

// ErrUnusablePair means the client certificate files were read and are not a
// usable pair for this runtime generation.
var ErrUnusablePair = errors.New("client certificate pair is not usable")

// Issued is one generation certificate written for a sidecar.
type Issued struct {
	Serial    string
	NotBefore time.Time
	NotAfter  time.Time
	Dir       string
}

// Authority is the host certificate authority.
type Authority struct {
	dir      string
	cert     *x509.Certificate
	key      *ecdsa.PrivateKey
	lifetime time.Duration
}

// Open loads the authority in dir, or creates it. lifetime is the validity
// of each generation certificate.
func Open(dir string, lifetime time.Duration) (*Authority, error) {
	if lifetime <= 0 {
		return nil, fmt.Errorf("certificate lifetime is required")
	}
	if err := makeDir(dir); err != nil {
		return nil, err
	}
	certPath := filepath.Join(dir, fileCACert)
	keyPath := filepath.Join(dir, fileCAKey)
	if _, err := os.Stat(certPath); os.IsNotExist(err) {
		// The certificate is written last, so without one no sidecar trusts this
		// directory yet. An issued certificate beside it means it was lost.
		used, err := issuedAny(dir)
		if err != nil {
			return nil, err
		}
		if used {
			return nil, brokenAuthority(fmt.Errorf("%s is missing", certPath))
		}
		if err := createAuthority(dir, time.Now()); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	cert, key, err := loadCertAndKey(certPath, keyPath)
	if err != nil {
		return nil, brokenAuthority(err)
	}
	return &Authority{dir: dir, cert: cert, key: key, lifetime: lifetime}, nil
}

// brokenAuthority refuses to continue. A new authority would cut off every
// running sidecar, so the operator restores the files.
func brokenAuthority(err error) error {
	return fmt.Errorf("the certificate authority is damaged and is not replaced automatically, restore its files: %w", err)
}

// issuedAny reports whether the authority in dir signed anything.
func issuedAny(dir string) (bool, error) {
	if _, err := os.Stat(filepath.Join(dir, fileServerCert)); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, runtimeDirName))
	if os.IsNotExist(err) {
		return false, nil
	}
	return len(entries) > 0, err
}

// EnsureServer returns a server TLS config whose certificate names ip.
// A pair that is damaged, that another authority signed, or that names a
// different address is replaced.
func (a *Authority) EnsureServer(ip net.IP) (*tls.Config, error) {
	if ip == nil || ip.To4() == nil {
		return nil, fmt.Errorf("control gateway address is required")
	}
	certPath := filepath.Join(a.dir, fileServerCert)
	keyPath := filepath.Join(a.dir, fileServerKey)
	if !a.serverUsable(certPath, keyPath, ip) {
		if err := a.issue(certPath, keyPath, &x509.Certificate{
			SerialNumber:          newSerial(),
			Subject:               pkix.Name{CommonName: "aic-control"},
			NotBefore:             time.Now().Add(-time.Minute),
			NotAfter:              time.Now().Add(authorityLifetime),
			KeyUsage:              x509.KeyUsageDigitalSignature,
			ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			IPAddresses:           []net.IP{ip},
			BasicConstraintsValid: true,
		}); err != nil {
			return nil, err
		}
	}
	leaf, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return &tls.Config{
		Certificates: []tls.Certificate{leaf},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

func (a *Authority) serverUsable(certPath, keyPath string, ip net.IP) bool {
	// Loading the pair also checks that the key belongs to the certificate.
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		return false
	}
	cert, err := loadCert(certPath)
	return err == nil && certHasIP(cert, ip) && cert.CheckSignatureFrom(a.cert) == nil
}

// requireRuntimeID rejects an empty id and any id that is not one path
// element under the runtime directory.
func requireRuntimeID(runtimeID string) error {
	if runtimeID == "" || runtimeID == "." || runtimeID == ".." || strings.Contains(runtimeID, "/") || strings.Contains(runtimeID, "\\") {
		return fmt.Errorf("runtime identity is required")
	}
	return nil
}

// Issue writes a generation certificate for runtimeID and returns its serial.
func (a *Authority) Issue(runtimeID string, generation int64) (Issued, error) {
	if err := requireRuntimeID(runtimeID); err != nil {
		return Issued{}, err
	}
	if generation < 1 {
		return Issued{}, fmt.Errorf("runtime identity is required")
	}
	dir := filepath.Join(a.dir, runtimeDirName, runtimeID)
	if err := makeDir(dir); err != nil {
		return Issued{}, err
	}
	uri, err := runtimeURI(runtimeID, generation)
	if err != nil {
		return Issued{}, err
	}
	now := time.Now()
	notBefore := now.Add(-time.Minute)
	notAfter := now.Add(a.lifetime)
	serial := newSerial()
	if err := a.issue(filepath.Join(dir, fileClientCert), filepath.Join(dir, fileClientKey), &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: runtimeID},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		URIs:                  []*url.URL{uri},
		BasicConstraintsValid: true,
	}); err != nil {
		return Issued{}, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})
	if err := writeSynced(filepath.Join(dir, fileCACert), caPEM, 0o644); err != nil {
		return Issued{}, err
	}
	return Issued{Serial: serial.Text(16), NotBefore: notBefore.UTC(), NotAfter: notAfter.UTC(), Dir: dir}, nil
}

// InspectClient reads the generation certificate directory. It does not write.
// The pair must match, be signed by this authority, and name runtimeID and generation.
func (a *Authority) InspectClient(runtimeID string, generation int64) (Issued, error) {
	if err := requireRuntimeID(runtimeID); err != nil {
		return Issued{}, err
	}
	if generation < 1 {
		return Issued{}, fmt.Errorf("runtime identity is required")
	}
	dir := filepath.Join(a.dir, runtimeDirName, runtimeID)
	certPath := filepath.Join(dir, fileClientCert)
	keyPath := filepath.Join(dir, fileClientKey)
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			return Issued{}, err
		}
		return Issued{}, fmt.Errorf("%w: %v", ErrUnusablePair, err)
	}
	cert, err := loadCert(certPath)
	if err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			return Issued{}, err
		}
		return Issued{}, fmt.Errorf("%w: %v", ErrUnusablePair, err)
	}
	if err := cert.CheckSignatureFrom(a.cert); err != nil {
		return Issued{}, fmt.Errorf("%w: %v", ErrUnusablePair, err)
	}
	id, seen, ok := RuntimeIdentity(cert)
	if !ok || id != runtimeID || seen != generation {
		return Issued{}, fmt.Errorf("%w: certificate identity does not match this runtime generation", ErrUnusablePair)
	}
	return Issued{Serial: cert.SerialNumber.Text(16), NotBefore: cert.NotBefore.UTC(), NotAfter: cert.NotAfter.UTC(), Dir: dir}, nil
}

// Dir is the certificate directory Issue writes for runtimeID.
// An id requireRuntimeID rejects yields the runtime directory itself.
func (a *Authority) Dir(runtimeID string) string {
	base := filepath.Join(a.dir, runtimeDirName)
	if requireRuntimeID(runtimeID) != nil {
		return base
	}
	return filepath.Join(base, runtimeID)
}

// Remove deletes the generation certificate directory for runtimeID.
func (a *Authority) Remove(runtimeID string) error {
	if err := requireRuntimeID(runtimeID); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(a.dir, runtimeDirName, runtimeID))
}

// LoadClientTLS reads the sidecar's certificate directory.
func LoadClientTLS(dir string) (*tls.Config, error) {
	leaf, err := tls.LoadX509KeyPair(filepath.Join(dir, fileClientCert), filepath.Join(dir, fileClientKey))
	if err != nil {
		return nil, err
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, fileCACert))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("authority certificate is empty")
	}
	return &tls.Config{
		Certificates: []tls.Certificate{leaf},
		RootCAs:      pool,
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// RuntimeIdentity reads the runtime id and generation from a client certificate.
func RuntimeIdentity(cert *x509.Certificate) (string, int64, bool) {
	if cert == nil {
		return "", 0, false
	}
	for _, uri := range cert.URIs {
		id, generation, ok := parseRuntimeURI(uri)
		if ok {
			return id, generation, true
		}
	}
	return "", 0, false
}

func (a *Authority) issue(certPath, keyPath string, template *x509.Certificate) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return err
	}
	return writePair(certPath, keyPath, der, key)
}

// writePair writes the key first, so a new certificate on disk has its key.
func writePair(certPath, keyPath string, der []byte, key *ecdsa.PrivateKey) error {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := writePEM(keyPath, "PRIVATE KEY", keyDER, 0o600); err != nil {
		return err
	}
	return writePEM(certPath, "CERTIFICATE", der, 0o644)
}

func createAuthority(dir string, now time.Time) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: "aic-ca"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(authorityLifetime),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	return writePair(filepath.Join(dir, fileCACert), filepath.Join(dir, fileCAKey), der, key)
}

func loadCertAndKey(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, err := loadCert(certPath)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, nil, fmt.Errorf("authority key is empty")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("authority key is not ECDSA")
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, nil, fmt.Errorf("authority key does not belong to its certificate")
	}
	return cert, key, nil
}

func loadCert(path string) (*x509.Certificate, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("%s is empty", path)
	}
	return x509.ParseCertificate(block.Bytes)
}

func writePEM(path, kind string, der []byte, mode os.FileMode) error {
	return writeSynced(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), mode)
}

// writeSynced replaces path. After it returns, a power cut leaves the whole file.
func writeSynced(path string, body []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(body)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if writeErr != nil {
			return writeErr
		}
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// makeDir creates dir and its missing parents, and syncs each new entry.
func makeDir(dir string) error {
	if info, err := os.Stat(dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", dir)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(dir)
	if parent != dir {
		if err := makeDir(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o750); err != nil && !os.IsExist(err) {
		return err
	}
	return syncDir(parent)
}

func newSerial() *big.Int {
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	buf[0] &= 0x7f
	n := new(big.Int).SetBytes(buf[:])
	if n.Sign() == 0 {
		return big.NewInt(1)
	}
	return n
}

func runtimeURI(runtimeID string, generation int64) (*url.URL, error) {
	return url.Parse("aic://runtime/" + runtimeID + "/generation/" + strconv.FormatInt(generation, 10))
}

func parseRuntimeURI(uri *url.URL) (string, int64, bool) {
	if uri == nil || uri.Scheme != "aic" || uri.Host != "runtime" {
		return "", 0, false
	}
	parts := strings.Split(strings.Trim(uri.Path, "/"), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "generation" {
		return "", 0, false
	}
	generation, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || generation < 1 {
		return "", 0, false
	}
	return parts[0], generation, true
}

func certHasIP(cert *x509.Certificate, ip net.IP) bool {
	for _, item := range cert.IPAddresses {
		if item.Equal(ip) {
			return true
		}
	}
	return false
}
