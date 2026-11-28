package clashsub

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func inlineTestPair(t *testing.T) (string, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func TestNormalizeClashProxyKeepsTransportAndInlineKeys(t *testing.T) {
	cert, key := inlineTestPair(t)
	nodes := []map[string]any{
		{"type": "vless", "certificate": cert, "private_key": key, "XHTTP_opts": map[string]any{"Download_Settings": map[string]any{"certificate": cert}}},
		{"type": "ss", "plugin-opts": map[string]any{"certificate": cert, "private-key": key, "headers": map[string]any{"private-key": "literal header"}}},
		{"type": "ssh", "private-key": key},
		{"type": "wireguard", "private-key": "raw-wireguard-base64", "dns": []any{"tls://1.1.1.1"}},
		{"type": "masque", "private-key": "DERBase64"},
		{"type": "openvpn", "tls-auth": "hex data", "ca": cert, "cert": cert, "key": key},
		{"type": "hysteria", "protocol": "wechat-video"},
		{"type": "hysteria", "protocol": "faketcp"},
		{"type": "hysteria", "Obfs_Protocol": "faketcp"},
	}
	for _, n := range nodes {
		n["name"] = "xui-clash-aaaaaaaaaaaaaaaaaaaaaaaa"
		n["INTERFACE_name"] = "fixture"
		n["Routing_Mark"] = 2
		if err := NormalizeProxy(n); err != nil {
			t.Fatalf("valid %s: %v", n["type"], err)
		}
		if n["interface-name"] != nil || n["routing-mark"] != nil || n["INTERFACE_name"] != nil || n["Routing_Mark"] != nil {
			t.Fatal("host policy preserved")
		}
		if err := NormalizeProxy(n); err != nil {
			t.Fatalf("second pass failed: %v", err)
		}
	}
}

func TestNormalizeClashProxyRejectsHostCredentialsAndRoles(t *testing.T) {
	cert, key := inlineTestPair(t)
	for _, n := range []map[string]any{
		{"type": "socks5", "certificate": "other/client.pem", "private-key": "other/key.pem"},
		{"type": "http", "certificate": cert, "private-key": "other/key.pem"},
		{"type": "http", "certificate": cert, "private-key": key, "Private_Key": "other.pem"},
		{"type": "ssh", "PRIVATE_KEY": "id_ed25519"},
		{"type": "ss", "Plugin_Opts": map[string]any{"certificate": "local.pem", "private-key": "local.key"}},
		{"type": "snell", "obfs-opts": map[string]any{"certificate": "local.pem", "private-key": "local.key"}},
		{"type": "hysteria2", "Realm_Opts": map[string]any{"certificate": "local.pem", "private-key": "local.key"}},
		{"type": "vless", "certificate": cert, "private-key": key, "xhttp-opts": map[string]any{"download-settings": map[string]any{"PRIVATE_KEY": "local.key"}}},
		{"type": "wireguard", "dns": []string{"dhcp://fixture"}},
		{"type": "zerotier", "dns": []any{"system"}},
		{"type": "rematch", "target-sub-rule": "requires-policy"},
	} {
		n["name"] = "xui-clash-aaaaaaaaaaaaaaaaaaaaaaaa"
		if err := NormalizeProxy(n); err == nil {
			t.Fatalf("%s with a host-dependent option accepted", n["type"])
		}
	}
}
