package sentryapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"supermetry/internal/debugfile"
	"supermetry/internal/replay"
)

const mappingName = "proguard/" + proguardID + ".txt"

type mappingPart struct {
	name string
	data []byte
}

func mappingZip(t *testing.T, files ...mappingPart) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := z.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMappingArchive(t *testing.T) {
	first := mappingPart{mappingName, proguardFile}
	second := mappingPart{strings.Replace(mappingName, "6a1b", "7a1b", 1), []byte("Example -> b:\n")}
	for _, files := range [][]mappingPart{{first}, {first, second}} {
		body, ct := multipartBody(t, "file", "upload.zip", mappingZip(t, files...))
		req := httptest.NewRequest("POST", "/", body)
		req.Header.Set("Content-Type", ct)
		tmp, err := os.CreateTemp(t.TempDir(), "zip")
		if err != nil {
			t.Fatal(err)
		}
		defer tmp.Close()
		blobs, err := replay.NewDiskStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		h := New(Deps{Blobs: blobs, DIFMaxBytes: int64(len(proguardFile))})
		got, err := h.readMappings(httptest.NewRecorder(), req, tmp)
		if err != nil || len(got) != len(files) {
			t.Fatalf("mappings = %d, err = %v", len(got), err)
		}
		for i, m := range got {
			sum, e, err := h.mappingChunks(t.Context(), m)
			if err != nil || sum != sha(files[i].data) || e.Name != files[i].name || len(e.Chunks) != 1 || e.Chunks[0] != sum {
				t.Fatalf("entry %d = %v, %s, %v", i, e, sum, err)
			}
			rc, err := blobs.Open(t.Context(), chunkKey(sum))
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || !bytes.Equal(data, files[i].data) {
				t.Fatalf("chunk %d = %q, %v", i, data, err)
			}
		}
	}
}

func TestMappingArchiveChunks(t *testing.T) {
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{Blobs: blobs, TempDir: t.TempDir()})
	data := bytes.Repeat(proguardFile, chunkSize/len(proguardFile)+1)
	raw := io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
	sum, e, err := h.mappingChunks(t.Context(), zipMapping{mappingName, raw})
	if err != nil || sum != sha(data) || len(e.Chunks) != 2 || e.Chunks[0] != sha(data[:chunkSize]) || e.Chunks[1] != sha(data[chunkSize:]) {
		t.Fatalf("chunks = %v, sum = %s, err = %v", e.Chunks, sum, err)
	}
	tmp, n, got, err := h.concatChunks(t.Context(), "mapping-*", e.Chunks, h.difMax())
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if n != int64(len(data)) || got != sum {
		t.Fatalf("assembled %d bytes, sum %s", n, got)
	}
}

func TestMappingArchiveRejected(t *testing.T) {
	good := mappingPart{mappingName, proguardFile}
	many := make([]mappingPart, maxMappingEntries+1)
	for i := range many {
		many[i] = good
	}
	forged := mappingZip(t, good)
	dir := bytes.Index(forged, []byte("PK\x01\x02"))
	binary.LittleEndian.PutUint32(forged[dir+24:], 1)
	for name, tc := range map[string]struct {
		data   []byte
		status int
	}{
		"broken":      {[]byte("bad"), 400},
		"empty":       {mappingZip(t), 400},
		"traversal":   {mappingZip(t, mappingPart{"../" + mappingName, proguardFile}), 400},
		"absolute":    {mappingZip(t, mappingPart{"/" + mappingName, proguardFile}), 400},
		"no UUID":     {mappingZip(t, mappingPart{"proguard/mapping.txt", proguardFile}), 400},
		"mixed":       {mappingZip(t, good, mappingPart{"lib.so", []byte("other")}), 400},
		"disguised":   {mappingZip(t, mappingPart{mappingName, []byte("other")}), 400},
		"entry count": {mappingZip(t, many...), 400},
		"forged size": {forged, 400},
		"expanded":    {mappingZip(t, mappingPart{mappingName, bytes.Repeat(proguardFile, 1000)}), 413},
		"compressed":  {make([]byte, maxRequestSize+1), 413},
	} {
		t.Run(name, func(t *testing.T) {
			h := New(Deps{TempDir: t.TempDir(), DIFMaxBytes: int64(len(proguardFile))})
			body, ct := multipartBody(t, "file", "upload.zip", tc.data)
			req := httptest.NewRequest("POST", "/", body)
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			h.dsyms(w, req, &call{})
			if w.Code != tc.status || tc.status == 400 && !strings.Contains(w.Body.String(), "debug-files upload") {
				t.Fatalf("%d: %s", w.Code, w.Body)
			}
			if used, peak := h.large.Used(); used != 0 || peak != 1 {
				t.Fatalf("upload places: used %d, peak %d", used, peak)
			}
			if entries, err := os.ReadDir(h.deps.TempDir); err != nil || len(entries) != 0 {
				t.Fatalf("temporary files = %v, %v", entries, err)
			}
		})
	}
}

func TestDsymsUpload(t *testing.T) {
	var builds atomic.Int32
	e := newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, raw io.ReaderAt, size int64, out io.Writer) ([]string, error) {
			builds.Add(1)
			_, err := io.Copy(out, io.NewSectionReader(raw, 0, size))
			return []string{"mapping", "indexed"}, err
		}}}
	})
	token := e.svc(t, e.owner, []string{Scope}, []int32{10})
	upload := func(files ...mappingPart) []difInfo {
		t.Helper()
		body, ct := multipartBody(t, "file", "upload.zip", mappingZip(t, files...))
		status, data := e.do(t, "POST", projBase+"10/files/dsyms/", token, body, "Content-Type", ct)
		var got []difInfo
		if status != 200 || json.Unmarshal(data, &got) != nil || len(got) != len(files) {
			t.Fatalf("%d: %s", status, data)
		}
		for i, d := range got {
			if d.ID == "" || d.UUID != debugfile.ProguardID(files[i].name) || d.DebugID != d.UUID || d.SymbolType != "proguard" || d.SHA1 != sha(files[i].data) || d.Size != int64(len(files[i].data)) || strings.Join(d.Data.Features, ",") != "mapping,indexed" || !e.hasBlob(t, "difs/"+itoa(e.owner.OrgID)+"/"+d.SHA1) {
				t.Fatalf("file %d = %+v", i, d)
			}
		}
		return got
	}
	first := mappingPart{mappingName, proguardFile}
	second := mappingPart{strings.Replace(mappingName, "6a1b", "7a1b", 1), []byte("Example -> b:\n")}
	one := upload(first)
	two := upload(first, second)
	if two[0].ID != one[0].ID || two[1].ID == one[0].ID || builds.Load() != 2 {
		t.Fatalf("repeat = %+v, builds = %d", two, builds.Load())
	}
	second.data = first.data
	alias := upload(second)
	if alias[0].ID == one[0].ID || builds.Load() != 2 {
		t.Fatal("another UUID should reuse the cache with its own row")
	}
	sum, req := e.difReq(first.data, first.name)
	if got := e.waitDIF(t, token, "10", sum, req); got["state"] != "ok" || got["dif"].(map[string]any)["id"] != one[0].ID {
		t.Fatalf("chunk poll = %v", got)
	}
}

func TestDsymsAuth(t *testing.T) {
	e := newEnv(t, nil)
	key := e.svc(t, e.owner, []string{Scope}, []int32{10})
	noScope := e.svc(t, e.owner, []string{"stats:read"}, nil)
	for _, tc := range []struct {
		token, project string
		status         int
	}{
		{"", "10", 401}, {noScope, "10", 403}, {key, "20", 403}, {key, "30", 404}, {key, "unknown", 404},
	} {
		for _, suffix := range []string{"files/dsyms/", "files/proguard-artifact-releases"} {
			if s, _ := e.do(t, "POST", projBase+tc.project+"/"+suffix, tc.token, nil); s != tc.status {
				t.Errorf("project %s %s: %d, want %d", tc.project, suffix, s, tc.status)
			}
		}
	}

	status, _ := e.json(t, "POST", projBase+"10/files/proguard-artifact-releases", key, map[string]any{"release_name": "com.example.fixture@1.0+1", "proguard_uuid": "6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b"})
	if status != 201 {
		t.Fatalf("mapping release = %d", status)
	}
}
