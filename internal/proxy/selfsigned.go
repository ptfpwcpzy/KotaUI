package proxy

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ptfpwcpzy/KotaUI/internal/config"
)

// ensureCertMu 串行化自签证书的检查/生成：并发调用（配置生成与订阅
// 同时触发）曾生成多张证书、指纹与落盘不一致。
var ensureCertMu sync.Mutex

// 自签证书全面板共用一张，存数据目录 certs/selfsigned.crt/.key，state 里只记
// 各入站开关，私钥不进 state。hy2/TUIC 共用同一指纹；开关关掉再打开、
// 删除入站都不动证书。
func selfSignedPaths(dataDir string) (string, string, error) {
	if dataDir == "" {
		return "", "", errors.New("数据目录为空，无法存放自签证书")
	}
	dir := filepath.Join(dataDir, "certs")
	return filepath.Join(dir, "selfsigned.crt"), filepath.Join(dir, "selfsigned.key"), nil
}

func selfSignedHost(domain string) string {
	if strings.TrimSpace(domain) == "" {
		return "localhost"
	}
	return strings.TrimSpace(domain)
}

// EnsureSelfSignedCert 返回共用自签证书/私钥路径与证书指纹（DER 的 SHA256 hex，
// 与 openssl x509 -fingerprint -sha256 一致）。已有可用证书直接复用；
// 共用证书缺失时先尝试把旧版每入站证书迁移一张过来保住指纹；
// 仍缺失、损坏、过期或 SAN 与当前域名/IP 不一致时重新生成长期证书。
func EnsureSelfSignedCert(dataDir, domain string) (string, string, string, error) {
	ensureCertMu.Lock()
	defer ensureCertMu.Unlock()
	certPath, keyPath, err := selfSignedPaths(dataDir)
	if err != nil {
		return "", "", "", err
	}
	host := selfSignedHost(domain)
	if cert, err := loadSelfSignedCert(certPath, keyPath); err == nil && certCoversHost(cert, host) && certCurrentlyValid(cert) {
		return certPath, keyPath, certFingerprint(cert), nil
	}
	if cert, err := migrateLegacySelfSignedCert(dataDir, certPath, keyPath, host); err == nil {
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

// certCurrentlyValid 报告证书在有效期内（NotBefore 已到、NotAfter 未过）。
func certCurrentlyValid(cert *x509.Certificate) bool {
	now := time.Now()
	return !now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}

// loadSelfSignedCert 解析证书并验私钥：私钥必须能解析且与证书公钥
// 配对，只查文件存在会把损坏/不配对的私钥留给核心，启动才爆。
func loadSelfSignedCert(certPath, keyPath string) (*x509.Certificate, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, errors.New("自签证书文件损坏")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, errors.New("自签私钥文件损坏")
	}
	signer, err := parsePrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, err
	}
	public, ok := cert.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !public.Equal(signer.Public()) {
		return nil, errors.New("自签证书与私钥不配对")
	}
	return cert, nil
}

func parsePrivateKey(der []byte) (crypto.Signer, error) {
	if key, err := x509.ParseECPrivateKey(der); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("自签私钥文件损坏")
	}
	signer, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errors.New("自签私钥类型不支持")
	}
	return signer, nil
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

// parseCertPEM 解析 PEM 证书（只取第一张）。
func parseCertPEM(body []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(body)
	if block == nil {
		return nil, errors.New("证书文件损坏")
	}
	return x509.ParseCertificate(block.Bytes)
}

func certFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func writeFileAtomic(path string, body []byte, perm os.FileMode) error {
	// 随机临时名：并发写同一目标时固定 .tmp 会互相踩。
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	defer os.Remove(tmp)
	if _, err := tmpFile.Write(body); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(perm); err != nil {
		tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// migrateLegacySelfSignedCert 把旧版 certs/selfsigned/<入站ID>.crt 里第一张
// 可用证书复制为共用证书，尽量保住已发链接的指纹。旧文件保留不引用，
// 回滚旧版仍可用；找不到可用旧证书返回错误，调用方重新生成。
func migrateLegacySelfSignedCert(dataDir, certPath, keyPath, host string) (*x509.Certificate, error) {
	entries, err := os.ReadDir(filepath.Join(dataDir, "certs", "selfsigned"))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".crt") {
			continue
		}
		legacyCert := filepath.Join(dataDir, "certs", "selfsigned", name)
		legacyKey := strings.TrimSuffix(legacyCert, ".crt") + ".key"
		cert, err := loadSelfSignedCert(legacyCert, legacyKey)
		if err != nil || !certCoversHost(cert, host) || !certCurrentlyValid(cert) {
			continue
		}
		certPEM, err := os.ReadFile(legacyCert)
		if err != nil {
			continue
		}
		keyPEM, err := os.ReadFile(legacyKey)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(keyPath, keyPEM, 0600); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(certPath, certPEM, 0600); err != nil {
			return nil, err
		}
		return cert, nil
	}
	return nil, errors.New("没有可迁移的旧自签证书")
}

// inboundTLS 返回入站 TLS 的证书/私钥路径与指纹。开关关时走面板证书、指纹为空；
// 开时用全面板共用自签证书（缺失自动生成），不依赖面板证书状态。
func inboundTLS(inbound config.Inbound, runtime config.Runtime) (string, string, string, error) {
	if !inbound.SelfSignedCert {
		return runtime.TLSCert, runtime.TLSKey, "", nil
	}
	dataDir := runtime.DataDir
	if dataDir == "" && runtime.SingBoxConfig != "" {
		dataDir = filepath.Dir(runtime.SingBoxConfig)
	}
	return EnsureSelfSignedCert(dataDir, runtime.Domain)
}

// tlsServerName 自签时与证书 SAN 一致；面板证书保持原有域名。
func tlsServerName(inbound config.Inbound, runtime config.Runtime) string {
	if inbound.SelfSignedCert {
		return selfSignedHost(runtime.Domain)
	}
	return runtime.Domain
}
