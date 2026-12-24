package installer

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // Git names files and folders by SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

var errSourceChanged = errors.New("the downloaded source is not the source of this release")

// sourceTree collects the files of a source archive and computes the hash that
// Git gives their folder, as git rev-parse TAG^{tree} prints it. The archive
// itself has no fixed checksum, because GitHub packs it anew.
type sourceTree map[string]any // name to sourceFile or sourceTree

type sourceFile struct {
	mode string
	hash []byte
}

const (
	gitFile    = "100644"
	gitProgram = "100755"
	gitLink    = "120000"
	gitFolder  = "40000"
)

// add notes one file. A path that comes twice, or that goes through a file or a
// link, would leave something else on the disk than the hash says.
func (t sourceTree) add(path, mode string, hash []byte) error {
	names := strings.Split(path, "/")
	for _, name := range names[:len(names)-1] {
		if t[name] == nil {
			t[name] = sourceTree{}
		}
		folder, ok := t[name].(sourceTree)
		if !ok {
			return fmt.Errorf("source archive path %q goes through a file", path)
		}
		t = folder
	}
	name := names[len(names)-1]
	if t[name] != nil {
		return fmt.Errorf("source archive has %q twice", path)
	}
	t[name] = sourceFile{mode: mode, hash: hash}
	return nil
}

func (t sourceTree) sum() []byte {
	type entry struct {
		key, mode, name string // Git sorts a folder as if its name ended in a slash
		hash            []byte
	}
	entries := make([]entry, 0, len(t))
	for name, item := range t {
		switch item := item.(type) {
		case sourceTree:
			entries = append(entries, entry{name + "/", gitFolder, name, item.sum()})
		case sourceFile:
			entries = append(entries, entry{name, item.mode, name, item.hash})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	var list bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&list, "%s %s\x00%s", e.mode, e.name, e.hash)
	}
	hash, _ := gitHash("tree", int64(list.Len()), &list, io.Discard) // memory only
	return hash
}

func (t sourceTree) String() string { return hex.EncodeToString(t.sum()) }

// gitHash copies r, which has size bytes, to w and returns the hash that Git
// gives them.
func gitHash(kind string, size int64, r io.Reader, w io.Writer) ([]byte, error) {
	hash := sha1.New() //nolint:gosec // see the import
	fmt.Fprintf(hash, "%s %d\x00", kind, size)
	if _, err := io.Copy(io.MultiWriter(w, hash), r); err != nil {
		return nil, err
	}
	return hash.Sum(nil), nil
}
