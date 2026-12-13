package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// 自签证书按入站单独存放在数据目录 certs/selfsigned/ 下，state 里只记开关，
// 私钥不进 state。关掉再打开复用同一张，指纹不变；删除入站时清理。
func selfSignedPaths(dataDir, inboundID string) (string, string, error) {
	if dataDir == "" {
		return "", "", errors.New("数据目录为空，无法存放自签证书")
	}
	for _, r := range inboundID {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", "", fmt.Errorf("入站 ID 无效：%q", inboundID)
		}
	}
	if inboundID == "" {
		return "", "", errors.New("入站 ID 为空，无法存放自签证书")
	}
	dir := filepath.Join(dataDir, "certs", "selfsigned")
	return filepath.Join(dir, inboundID+".crt"), filepath.Join(dir, inboundID+".key"), nil
}

func selfSignedHost(domain string) string {
	if strings.TrimSpace(domain) == "" {
		return "localhost"
	}
	return strings.TrimSpace(domain)
}

// EnsureSelfSignedCert 返回入站自签证书/私钥路径与证书指纹（DER 的 SHA256 hex，
// 与 openssl x509 -fingerprint -sha256 一致）。已有可用证书直接复用；
// 缺失、损坏、过期或 SAN 与当前域名/IP 不一致时重新生成长期证书。
func EnsureSelfSignedCert(dataDir, inboundID, domain string) (string, string, string, error) {
	certPath, keyPath, err := selfSignedPaths(dataDir, inboundID)
	if err != nil {
		return "", "", "", err
	}
	host := selfSignedHost(domain)
	if cert, err := loadSelfSignedCert(certPath, keyPath); err == nil && certCoversHost(cert, host) && time.Now().Before(cert.NotAfter) {
		return certPath, keyPath, certFingerprint(cert), nil
	}
	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		return "", "", "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", "", "", err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", "", "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := writeFileAtomic(keyPath, keyPEM, 0600); err != nil {
		return "", "", "", err
	}
	if err := writeFileAtomic(certPath, certPEM, 0600); err != nil {
		return "", "", "", err
	}
	sum := sha256.Sum256(der)
	return certPath, keyPath, hex.EncodeToString(sum[:]), nil
}

func loadSelfSignedCert(certPath, keyPath string) (*x509.Certificate, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(keyPath); err != nil {
		return nil, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, errors.New("自签证书文件损坏")
	}
	return x509.ParseCertificate(block.Bytes)
}

func certCoversHost(cert *x509.Certificate, host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		for _, san := range cert.IPAddresses {
			if san.Equal(ip) {
				return true
			}
		}
		return false
	}
	for _, san := range cert.DNSNames {
		if strings.EqualFold(san, host) {
			return true
		}
	}
	return false
}

func certFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func writeFileAtomic(path string, body []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// RemoveSelfSignedCert 删除入站的自签证书文件，不存在不报错。
func RemoveSelfSignedCert(dataDir, inboundID string) {
	certPath, keyPath, err := selfSignedPaths(dataDir, inboundID)
	if err != nil {
		return
	}
	_ = os.Remove(certPath)
	_ = os.Remove(keyPath)
}

// inboundTLS 返回入站 TLS 的证书/私钥路径与指纹。开关关时走面板证书、指纹为空；
// 开时用该入站自签证书（缺失自动生成），不依赖面板证书状态。
func inboundTLS(inbound config.Inbound, runtime config.Runtime) (string, string, string, error) {
	if !inbound.SelfSignedCert {
		return runtime.TLSCert, runtime.TLSKey, "", nil
	}
	dataDir := runtime.DataDir
	if dataDir == "" && runtime.SingBoxConfig != "" {
		dataDir = filepath.Dir(runtime.SingBoxConfig)
	}
	return EnsureSelfSignedCert(dataDir, inbound.ID, runtime.Domain)
}

// tlsServerName 自签时与证书 SAN 一致；面板证书保持原有域名。
func tlsServerName(inbound config.Inbound, runtime config.Runtime) string {
	if inbound.SelfSignedCert {
		return selfSignedHost(runtime.Domain)
	}
	return runtime.Domain
}
