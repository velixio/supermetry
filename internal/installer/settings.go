package installer

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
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

// dialect is the program that reads a settings file. They disagree about
// comments after a value and backslashes at the end of a line.
type dialect int

const (
	dotenvDialect  dialect = iota // config.LoadDotEnv: takes the rest of the line
	systemdDialect                // EnvironmentFile=: the same, and a final backslash joins lines
	composeDialect                // env_file: " #" starts a comment
)

// settingsFile is an installed settings file. Lines the installer does not
// change are kept byte for byte.
type settingsFile struct {
	path   string
	reader dialect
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
	// comment is the text after the value, starting at the space before "#".
	// Only Compose skips it; the other readers make it part of the value.
	comment string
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
func loadSettings(path string, reader dialect, readFile func(string) ([]byte, error)) (settingsFile, error) {
	file := settingsFile{path: path, reader: reader}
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

// parse splits the file into lines the way its reader does. Errors name the
// line but never show it: it may hold a secret.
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
		if f.reader == systemdDialect && strings.HasSuffix(value, `\`) {
			return fmt.Errorf("%s:%d ends with a backslash, which continues the value on the next line", f.path, i+1)
		}
		line.key = key
		if line.value, line.comment, ok = splitValue(value, f.reader); !ok {
			return fmt.Errorf("%s:%d has a quote that is not closed", f.path, i+1)
		}
		f.lines = append(f.lines, line)
	}
	return nil
}

// splitValue removes surrounding quotes and separates a trailing comment. It
// reports false for a quote that would continue on the next line.
func splitValue(value string, reader dialect) (string, string, bool) {
	if value != "" && (value[0] == '"' || value[0] == '\'') {
		end := closingQuote(value)
		if end < 0 {
			return value, "", reader == dotenvDialect
		}
		rest := value[end+1:]
		if rest == "" || (strings.HasPrefix(strings.TrimSpace(rest), "#") && strings.HasPrefix(rest, " ")) {
			return value[1:end], rest, true
		}
		if value[len(value)-1] == value[0] {
			return value[1 : len(value)-1], "", true
		}
		return value, "", true
	}
	if at := strings.Index(value, " #"); at >= 0 {
		return strings.TrimSpace(value[:at]), value[at:], true
	}
	return value, "", true
}

func closingQuote(value string) int {
	for i := 1; i < len(value); i++ {
		if value[i] == '\\' && value[0] == '"' {
			i++
		} else if value[i] == value[0] {
			return i
		}
	}
	return -1
}

// commented reports whether a comment after the value of key would be read as
// part of the value.
func (f settingsFile) commented(key string) bool {
	for _, line := range f.lines {
		if line.key == key && line.comment != "" && f.reader != composeDialect {
			return true
		}
	}
	return false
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
			if line.value != s.value || (line.comment != "" && f.reader != composeDialect) {
				merged.lines[i].text = line.prefix + s.key + "=" + s.value
				merged.lines[i].value = s.value
				if f.reader == composeDialect {
					merged.lines[i].text += line.comment
				} else {
					merged.lines[i].comment = ""
				}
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
			if line.comment != "" {
				values[line.key] += line.comment // config.LoadDotEnv keeps it
			}
		}
	}
	return values, nil
}

// errChanged stops an installer that would overwrite an edit made meanwhile.
func errChanged(path string) error {
	return fmt.Errorf("%s was changed while the installer was running. It was left as it is. Run the installer again", path)
}

// replaceFile atomically replaces an existing file, keeping its owner and mode.
// With backup, it first saves the previous content next to the file, with the
// same owner and mode, and returns the name of that copy.
func replaceFile(path string, previous, data []byte, backup bool) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	like := func(file *os.File) error {
		if err := copyOwner(file, info); err != nil {
			return fmt.Errorf("keep the owner of %s: %w", path, err)
		}
		return file.Chmod(info.Mode().Perm())
	}
	saved := ""
	if backup {
		if saved, err = saveBackup(path, previous, like); err != nil {
			return "", fmt.Errorf("back up %s: %w", path, err)
		}
	}
	return saved, writeAtomic(target, data, func(file *os.File) error {
		current, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, previous) {
			return errChanged(path)
		}
		return like(file)
	})
}

// saveBackup writes data to a new, dated file next to path. It never replaces
// or deletes a file: any older copy may hold the only secret key that still
// opens the stored data. Content that already has a dated copy is not saved
// again, so copies are only added when the operator changed something.
func saveBackup(path string, data []byte, prepare func(*os.File) error) (string, error) {
	existing, err := siblings(path + ".bak-")
	if err != nil {
		return "", err
	}
	for _, name := range existing {
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if saved, err := os.ReadFile(name); err == nil && bytes.Equal(saved, data) {
			return name, nil
		}
	}
	base := path + ".bak-" + time.Now().UTC().Format("20060102-150405")
	for attempt := 1; attempt <= 100; attempt++ {
		name := base
		if attempt > 1 {
			name = fmt.Sprintf("%s-%d", base, attempt)
		}
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		err = prepare(file)
		if err == nil {
			_, err = file.Write(data)
		}
		if err == nil {
			err = file.Sync()
		}
		if err = errors.Join(err, file.Close()); err != nil {
			os.Remove(name) // created above, incomplete
			return "", err
		}
		return name, nil
	}
	return "", errors.New("no free backup name")
}

// siblings lists the files whose path starts with prefix.
func siblings(prefix string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Dir(prefix))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(prefix)) && !entry.IsDir() {
			names = append(names, filepath.Join(filepath.Dir(prefix), entry.Name()))
		}
	}
	return names, nil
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
