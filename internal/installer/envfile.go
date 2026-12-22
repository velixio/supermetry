package installer

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
)

// EnvValues are the settings written by the installer.
type EnvValues struct {
	DatabaseURL      string
	BaseURL          string
	Listen           string
	TrustedProxies   string
	SecretKey        string
	Docker           bool
	PostgresPassword string
}

// NewSecretKey returns a standard-base64 encoding of 32 random bytes.
func NewSecretKey() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// RenderEnv renders settings in the subset of dotenv syntax config.LoadDotEnv
// accepts. PostgreSQL URLs percent-encode reserved credential characters.
func RenderEnv(v EnvValues) []byte {
	var b strings.Builder
	writeEnv(&b, "SUPERMETRY_DATABASE_URL", v.DatabaseURL)
	writeEnv(&b, "SUPERMETRY_BASE_URL", v.BaseURL)
	writeEnv(&b, "SUPERMETRY_LISTEN", v.Listen)
	writeEnv(&b, "SUPERMETRY_TRUSTED_PROXIES", v.TrustedProxies)
	writeEnv(&b, "SUPERMETRY_SECRET_KEY", v.SecretKey)
	if v.Docker {
		writeEnv(&b, "POSTGRES_PASSWORD", v.PostgresPassword)
	}
	b.WriteString("\n# Optional. Fill in any time, then restart Supermetry.\n")
	b.WriteString("# SUPERMETRY_SMTP_HOST=\n")
	b.WriteString("# SUPERMETRY_SMTP_PORT=\n")
	b.WriteString("# SUPERMETRY_SMTP_USER=\n")
	b.WriteString("# SUPERMETRY_SMTP_PASS=\n")
	b.WriteString("# SUPERMETRY_SMTP_FROM=\n")
	return []byte(b.String())
}

func writeEnv(b *strings.Builder, key, value string) {
	if value != "" {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(value)
		b.WriteByte('\n')
	}
}
