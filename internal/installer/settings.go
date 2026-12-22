package installer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	keyDatabaseURL      = "SUPERMETRY_DATABASE_URL"
	keyBaseURL          = "SUPERMETRY_BASE_URL"
	keyListen           = "SUPERMETRY_LISTEN"
	keyTrustedProxies   = "SUPERMETRY_TRUSTED_PROXIES"
	keySecretKey        = "SUPERMETRY_SECRET_KEY"
	keyPostgresPassword = "POSTGRES_PASSWORD"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// settingsFile is an installed settings file. Lines the installer does not
// change are kept byte for byte.
type settingsFile struct {
	path   string
	exists bool
	data   []byte
	lines  []settingsLine
}

type settingsLine struct {
	text   string // without the line ending
	ending string
	prefix string // "export " when present
	key    string // empty for blank lines and comments
	value  string
}

// setting is one value the installer wants in the settings file. A value that
// was not given in this run is only a default: it never replaces an installed one.
type setting struct {
	key   string
	value string
	given bool
}

// loadSettings reads the settings file at path. Only a file that is certainly
// absent counts as a new installation. Any other failure is an error, because
// treating it as "no settings" would replace the secret key.
func loadSettings(path string, readFile func(string) ([]byte, error)) (settingsFile, error) {
	file := settingsFile{path: path}
	data, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, linkErr := os.Readlink(path); linkErr != nil {
			return file, nil
		}
	}
	if err != nil {
		return file, fmt.Errorf("cannot read the installed settings: %w. They hold the secret key, so the installer will not replace them. Nothing was changed. Make the file readable or run the installer as root", err)
	}
	file.exists = true
	file.data = data
	if err := file.parse(); err != nil {
		return file, fmt.Errorf("cannot use the installed settings: %w. They hold the secret key, so the installer will not replace them. Nothing was changed. Fix that line, then run the installer again", err)
	}
	return file, nil
}

// parse accepts what config.LoadDotEnv, systemd and Docker Compose all read the
// same way. Errors name the line but never show it: it may hold a secret.
func (f *settingsFile) parse() error {
	for i, raw := range strings.SplitAfter(string(f.data), "\n") {
		if raw == "" {
			continue
		}
		line := settingsLine{text: strings.TrimRight(raw, "\r\n")}
		line.ending = raw[len(line.text):]
		text := strings.TrimSpace(line.text)
		if text == "" || text[0] == '#' || text[0] == ';' {
			f.lines = append(f.lines, line)
			continue
		}
		if rest, ok := strings.CutPrefix(text, "export "); ok {
			line.prefix, text = "export ", rest
		}
		key, value, ok := strings.Cut(text, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || !envKeyPattern.MatchString(key) {
			return fmt.Errorf("%s:%d is not KEY=VALUE", f.path, i+1)
		}
		if strings.HasSuffix(value, `\`) {
			return fmt.Errorf("%s:%d ends with a backslash, which continues the value on the next line", f.path, i+1)
		}
		if value != "" && (value[0] == '"' || value[0] == '\'') {
			quote := value[:1]
			switch {
			case len(value) >= 2 && strings.HasSuffix(value, quote):
				value = value[1 : len(value)-1]
			case !strings.Contains(value[1:], quote):
				return fmt.Errorf("%s:%d has a quote that is not closed", f.path, i+1)
			}
		}
		line.key, line.value = key, value
		f.lines = append(f.lines, line)
	}
	return nil
}

// value returns the last value of key, which is the one systemd and Docker use.
func (f settingsFile) value(key string) string {
	for i := len(f.lines) - 1; i >= 0; i-- {
		if f.lines[i].key == key {
			return f.lines[i].value
		}
	}
	return ""
}

// ambiguous reports whether key is set more than once with different values.
func (f settingsFile) ambiguous(key string) bool {
	seen, first := false, ""
	for _, line := range f.lines {
		if line.key != key {
			continue
		}
		if seen && line.value != first {
			return true
		}
		seen, first = true, line.value
	}
	return false
}

// merge applies settings and keeps every other line, comment and value.
func (f settingsFile) merge(settings []setting) (settingsFile, error) {
	merged := f
	merged.lines = append([]settingsLine(nil), f.lines...)
	for _, s := range settings {
		if s.value == "" {
			continue
		}
		if !s.given {
			if f.ambiguous(s.key) {
				return merged, fmt.Errorf("%s sets %s more than once with different values. Nothing was changed. Keep the line that is in use, then run the installer again", f.path, s.key)
			}
			if f.value(s.key) != "" {
				continue
			}
		}
		found := false
		for i, line := range merged.lines {
			if line.key != s.key {
				continue
			}
			found = true
			if line.value != s.value {
				merged.lines[i].text = line.prefix + s.key + "=" + s.value
				merged.lines[i].value = s.value
			}
		}
		if !found {
			if n := len(merged.lines); n > 0 && merged.lines[n-1].ending == "" {
				merged.lines[n-1].ending = "\n"
			}
			merged.lines = append(merged.lines, settingsLine{text: s.key + "=" + s.value, ending: "\n", key: s.key, value: s.value})
		}
	}
	var b strings.Builder
	for _, line := range merged.lines {
		b.WriteString(line.text)
		b.WriteString(line.ending)
	}
	merged.data = []byte(b.String())
	return merged, nil
}

// readDotEnv returns the values of a dotenv file that is only offered as
// answers. The first value of a repeated key wins, as in config.LoadDotEnv.
func readDotEnv(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	file := settingsFile{path: path, data: data}
	if err := file.parse(); err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, line := range file.lines {
		if _, seen := values[line.key]; !seen && line.key != "" {
			values[line.key] = line.value
		}
	}
	return values, nil
}

func backupPath(path string) string { return path + ".bak" }

// replaceFile atomically replaces an existing file, keeping its owner and mode,
// after saving the previous content next to it with the same owner and mode.
func replaceFile(path string, previous, data []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	like := func(file *os.File) error {
		if err := copyOwner(file, info); err != nil {
			return fmt.Errorf("keep the owner of %s: %w", path, err)
		}
		return file.Chmod(info.Mode().Perm())
	}
	if err := writeAtomic(backupPath(path), previous, like); err != nil {
		return fmt.Errorf("back up %s: %w", path, err)
	}
	return writeAtomic(target, data, like)
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	return writeAtomic(path, data, func(file *os.File) error { return file.Chmod(mode) })
}

// writeAtomic writes data to a private temporary file in the same directory,
// lets prepare set its owner and mode, then renames it over path.
func writeAtomic(path string, data []byte, prepare func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".supermetry-install-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := prepare(tmp); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
