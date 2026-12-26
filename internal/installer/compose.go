package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
	"time"

	"supermetry/internal/download"
)

//go:embed templates/docker-compose.yml.tmpl
var composeTemplate string

//go:embed templates/docker-compose-v0.1.0.yml.tmpl
var composeTemplateV010 string

//go:embed templates/docker-compose-v0.1.38.yml.tmpl
var composeTemplateV0138 string

// earlierComposeTemplates holds every template that a release has shipped before
// the current one, named after its first release. When the template changes
// after a release, keep the old one here: otherwise the files it wrote look
// edited and every Docker upgrade stops.
var earlierComposeTemplates = []string{composeTemplateV010, composeTemplateV0138}

// ComposeValues controls the generated Docker Compose file.
type ComposeValues struct {
	Version    string
	Image      string
	Ref        string // downloaded image, by default the tag of Version
	ListenHost string
	Port       string
	Updater    bool
	UpdaterGID string
}

// RenderCompose renders the bundled app and PostgreSQL services.
func RenderCompose(c ComposeValues) []byte {
	c.Version = releaseNumber(c.Version)
	return renderCompose(composeTemplate, c)
}

func renderCompose(source string, c ComposeValues) []byte {
	if c.Version == "" {
		c.Version = "latest"
	}
	tmpl := template.Must(template.New("compose").Option("missingkey=error").Parse(source))
	var out bytes.Buffer
	if err := tmpl.Execute(&out, c); err != nil {
		panic(err)
	}
	return out.Bytes()
}

// Limits on the source of a Docker build, which is about 30 MB, and 60 MB unpacked.
const (
	sourceTimeout    = 30 * time.Minute
	maxSourceArchive = 200 << 20
	maxSourceTree    = 1 << 30
)

func prepareDockerBuildSource(ctx context.Context, opts Options, tree string) error {
	// Ctrl+C ends the download, and the unfinished source is removed.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	return fetchDockerBuildSource(ctx, http.DefaultClient, opts, tree)
}

// fetchDockerBuildSource replaces the source in the installation folder. It
// compares the download with tree, the Git hash of the release's files, if that
// is known. The source that is there stays until the new one is complete.
func fetchDockerBuildSource(ctx context.Context, client *http.Client, opts Options, tree string) error {
	_, sourceURL, sourceDir := dockerSource(opts)
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return err
	}
	resp, err := download.Do(client, req, func(attempt, attempts int) {
		fmt.Fprintf(os.Stderr, "The download did not work; trying again (%d of %d)\n", attempt, attempts)
	})
	if err != nil {
		return fmt.Errorf("download Docker build source: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download Docker build source: HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return fmt.Errorf("create Docker build source directory: %w", err)
	}
	fresh, err := os.MkdirTemp(opts.Dir, ".src-")
	if err != nil {
		return fmt.Errorf("create Docker build source directory: %w", err)
	}
	defer os.RemoveAll(fresh)
	if err := os.Chmod(fresh, 0o755); err != nil {
		return fmt.Errorf("create Docker build source directory: %w", err)
	}
	got, err := extractSourceArchive(&limitedReader{resp.Body, maxSourceArchive}, fresh)
	if err != nil {
		return err
	}
	if tree != "" && got != tree {
		return fmt.Errorf("%w (expected %s, got %s). Nothing was changed", errSourceChanged, tree, got)
	}
	if err := swapFolder(fresh, sourceDir); err != nil {
		return err
	}
	return ctx.Err() // Ctrl+C during the swap, which did not end it
}

// leftoverSources lists the folders of installers that were killed while they
// replaced the source. One of them can be the only copy of the old source.
func leftoverSources(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var found []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".src-") {
			found = append(found, filepath.Join(dir, entry.Name()))
		}
	}
	return found
}

// swapFolder puts fresh in the place of current, which stays if that fails.
func swapFolder(fresh, current string) error {
	old := fresh + ".old"
	if err := os.Rename(current, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace Docker build source: %w. The old source is still there", err)
	}
	if err := os.Rename(fresh, current); err != nil {
		if back := os.Rename(old, current); back != nil && !errors.Is(back, os.ErrNotExist) {
			return fmt.Errorf("replace Docker build source: %w. The old source is in %s", errors.Join(err, back), old)
		}
		return fmt.Errorf("replace Docker build source: %w. The old source is still there", err)
	}
	if err := os.RemoveAll(old); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not remove the old source in %s: %v\n", old, err)
	}
	return nil
}

// limitedReader fails after left bytes, unlike io.LimitedReader, which ends the
// file there.
type limitedReader struct {
	io.Reader
	left int64
}

func (r *limitedReader) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if r.left -= int64(n); r.left < 0 {
		return 0, errors.New("the source archive is too large")
	}
	return n, err
}

func dockerSource(opts Options) (archive, sourceURL, sourceDir string) {
	version := opts.Version
	if version == "" || version == "latest" {
		version = "main"
	}
	if version != "main" && !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	archive = filepath.Join(opts.Dir, "supermetry-"+version+".tar.gz")
	sourceDir = filepath.Join(opts.Dir, "src")
	sourceURL = "https://github.com/velixio/supermetry/archive/refs/heads/main.tar.gz"
	if version != "main" {
		sourceURL = "https://github.com/velixio/supermetry/archive/refs/tags/" + version + ".tar.gz"
	}
	return archive, sourceURL, sourceDir
}

// extractSourceArchive returns the Git hash of the files it has unpacked.
func extractSourceArchive(r io.Reader, destination string) (string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", fmt.Errorf("open source archive: %w", err)
	}
	defer gz.Close()
	archive := tar.NewReader(&limitedReader{gz, maxSourceTree})
	tree := sourceTree{}
	for {
		header, err := archive.Next()
		if err == io.EOF {
			return tree.String(), nil
		}
		if err != nil {
			return "", fmt.Errorf("read source archive: %w", err)
		}
		_, relative, ok := strings.Cut(filepath.ToSlash(header.Name), "/")
		if !ok || relative == "" {
			continue
		}
		relative = filepath.Clean(filepath.FromSlash(relative))
		if relative == "." || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("unsafe source archive path %q", header.Name)
		}
		target := filepath.Join(destination, relative)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(header.Mode)&0o755); err != nil {
				return "", err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(header.Mode)&0o755)
			if err != nil {
				return "", err
			}
			hash, copyErr := gitHash("blob", header.Size, archive, file)
			closeErr := file.Close()
			if copyErr != nil {
				return "", copyErr
			}
			if closeErr != nil {
				return "", closeErr
			}
			mode := gitFile
			if header.Mode&0o100 != 0 {
				mode = gitProgram
			}
			if err := tree.add(filepath.ToSlash(relative), mode, hash); err != nil {
				return "", err
			}
		case tar.TypeSymlink:
			link := filepath.Clean(filepath.FromSlash(header.Linkname))
			if filepath.IsAbs(link) || link == ".." || strings.HasPrefix(link, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("unsafe source archive link %q", header.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			if err := os.Symlink(link, target); err != nil {
				return "", err
			}
			hash, err := gitHash("blob", int64(len(header.Linkname)), strings.NewReader(header.Linkname), io.Discard)
			if err != nil {
				return "", err
			}
			if err := tree.add(filepath.ToSlash(relative), gitLink, hash); err != nil {
				return "", err
			}
		}
	}
}
