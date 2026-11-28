package model

import (
	"encoding/json"
	"errors"
)

// ValidateSOCKS5Credentials checks the one-byte lengths in RFC 1929.
func ValidateSOCKS5Credentials(username, password string) error {
	if len(username) == 0 || len(username) > 255 {
		return errors.New("SOCKS5 username must contain 1 to 255 bytes")
	}
	if len(password) == 0 || len(password) > 255 {
		return errors.New("SOCKS5 password must contain 1 to 255 bytes")
	}
	return nil
}

func socks5Settings(settings string) (string, bool) {
	var stored struct {
		Clients []struct {
			Email    string
			Password string
			Enable   *bool
		}
		UDP bool
		IP  string
	}
	if err := json.Unmarshal([]byte(settings), &stored); err != nil {
		return "", false
	}
	accounts := make([]map[string]string, 0, len(stored.Clients))
	for _, client := range stored.Clients {
		if (client.Enable != nil && !*client.Enable) || ValidateSOCKS5Credentials(client.Email, client.Password) != nil {
			continue
		}
		accounts = append(accounts, map[string]string{"user": client.Email, "pass": client.Password})
	}
	// Xray also accepts HTTP on SOCKS listeners. Its HTTP handler only asks
	// for authentication when at least one account exists.
	if len(accounts) == 0 {
		return "", false
	}
	wire := map[string]any{"auth": "password", "accounts": accounts, "udp": stored.UDP}
	if stored.IP != "" {
		wire["ip"] = stored.IP
	}
	out, _ := json.Marshal(wire)
	return string(out), true
}
