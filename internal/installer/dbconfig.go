package installer

import (
	"net"
	"net/url"
	"strings"
)

// DBConfig contains either a complete PostgreSQL URL or its component parts.
type DBConfig struct {
	URL        string
	Host       string
	Port       string
	User       string
	Password   string
	Name       string
	SSLMode    string
	Parameters string
}

// ConnString returns a PostgreSQL connection URL with credentials escaped.
func (c DBConfig) ConnString() string {
	if c.URL != "" {
		return c.URL
	}
	sslmode := c.SSLMode
	if sslmode == "" {
		sslmode = "require"
		if c.Host == "localhost" || c.Host == "127.0.0.1" || c.Host == "::1" {
			sslmode = "disable"
		}
	}
	query, _ := url.ParseQuery(c.Parameters)
	query.Set("sslmode", sslmode)
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.User, c.Password),
		Host:   net.JoinHostPort(c.Host, c.Port),
		Path:   "/" + c.Name,
	}
	// A URL cannot hold the folder of a local socket as its host.
	if strings.HasPrefix(c.Host, "/") {
		u.Host = ""
		query.Set("host", c.Host)
		query.Set("port", c.Port)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func databaseParts(raw string) DBConfig {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return DBConfig{}
	}
	password, _ := u.User.Password()
	query := u.Query()
	parts := DBConfig{
		Host: u.Hostname(), Port: u.Port(), User: u.User.Username(), Password: password,
		Name: strings.TrimPrefix(u.Path, "/"),
	}
	for key, field := range map[string]*string{
		"host": &parts.Host, "port": &parts.Port, "user": &parts.User,
		"password": &parts.Password, "dbname": &parts.Name, "sslmode": &parts.SSLMode,
	} {
		if query.Has(key) {
			*field = query.Get(key)
			query.Del(key)
		}
	}
	parts.Parameters = query.Encode()
	return parts
}
