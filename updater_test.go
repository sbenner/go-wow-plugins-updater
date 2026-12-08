package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type mockTransport func(http.ResponseWriter, *http.Request)

func (transport mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	transport(recorder, req)
	return recorder.Result(), nil
}

func mockClient(handler mockTransport) *http.Client {
	return &http.Client{Transport: handler}
}

func zipBytes(t *testing.T, headers ...zip.FileHeader) []byte {
	t.Helper()
	var data bytes.Buffer
	z := zip.NewWriter(&data)
	for _, h := range headers {
		w, err := z.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("new files")); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func checkContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func exampleRelease(id int) release {
	r := release{ID: id, ModID: 13501, GameID: wowGame, IsAvailable: true,
		DisplayName: fmt.Sprint(id), FileName: "Addon.zip", ReleaseType: stableRelease,
		FileDate: time.Unix(int64(id), 0).UTC()}
	r.SortableGameVersions = append(r.SortableGameVersions, struct{ GameVersionTypeID int }{retailType})
	return r
}

func sendPage(w http.ResponseWriter, index, total int, files []release) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": files, "pagination": map[string]int{
			"index": index, "resultCount": len(files), "totalCount": total,
		},
	})
}

func TestLatestStableRetailAcrossPages(t *testing.T) {
	s := mockClient(func(w http.ResponseWriter, req *http.Request) {
		query := req.URL.Query()
		if req.URL.Path != "/v1/mods/13501/files" || query.Get("gameVersionTypeId") != "517" || req.Header.Get("x-api-key") != "test" {
			t.Errorf("unexpected API request: %s", req.URL)
		}
		switch query.Get("index") {
		case "0":
			classic, beta, unavailable := exampleRelease(10), exampleRelease(11), exampleRelease(12)
			classic.SortableGameVersions[0].GameVersionTypeID = 67408
			beta.ReleaseType = 2
			unavailable.IsAvailable = false
			sendPage(w, 0, 6, []release{classic, beta, unavailable, exampleRelease(1)})
		case "4":
			sendPage(w, 4, 6, []release{exampleRelease(3), exampleRelease(2)})
		default:
			t.Errorf("unexpected page: %s", req.URL)
			w.WriteHeader(400)
		}
	})
	api := curseForge{base: "https://api.example.test", client: s, key: "test"}
	got, err := api.latest(context.Background(), 13501)
	if err != nil || got.ID != 3 {
		t.Fatalf("latest = %d, %v", got.ID, err)
	}
}

func TestExtractRejectsUnsafeEntries(t *testing.T) {
	for _, name := range []string{"../outside", "/absolute", "Addon/../../escape", "Addon/Bad\\Path", "Addon/file:stream", "Addon/link", "Addon/addon.toc", "Extra/root.txt"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			entry := zip.FileHeader{Name: name}
			if name == "Addon/link" {
				entry.SetMode(os.ModeSymlink | 0777)
			}
			path := filepath.Join(dir, "test.zip")
			put(t, path, zipBytes(t, zip.FileHeader{Name: "Addon/Addon.toc"}, entry))
			if _, err := extractArchive(path, filepath.Join(dir, "stage")); err == nil {
				t.Fatal("expected extraction failure")
			}
		})
	}
}

func TestChecksumMetadata(t *testing.T) {
	md := md5.Sum([]byte("test"))
	r := release{Hashes: []fileHash{{hex.EncodeToString(md[:]), 2}}}
	got, _, err := checksum(r)
	if err != nil || got.Size() != md5.Size {
		t.Fatalf("expected MD5 fallback, got %v", err)
	}
	r.Hashes = append(r.Hashes, fileHash{"bogus", 1})
	if _, _, err := checksum(r); err == nil {
		t.Fatal("expected malformed preferred hash to fail")
	}
	if _, _, err := checksum(release{}); err == nil {
		t.Fatal("expected missing hash to fail")
	}
}

func TestUpdate(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Interface", "AddOns")
	toc := filepath.Join(dir, "Addon", "Addon.toc")
	settings := filepath.Join(root, "WTF", "Account", "SavedVariables", "Addon.lua")
	unrelated := filepath.Join(dir, "Other", "Other.toc")
	put(t, toc, []byte("old"))
	put(t, settings, []byte("settings"))
	put(t, unrelated, []byte("unrelated"))

	data := zipBytes(t, zip.FileHeader{Name: "Addon/Addon.toc"}, zip.FileHeader{Name: "Addon_Module/Addon_Module_Mainline.toc"})
	sum := sha1.Sum(data)
	downloads := 0
	s := mockClient(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("x-api-key") != "" {
			t.Error("API key leaked to download server")
		}
		downloads++
		_, _ = w.Write(data)
	})

	r := exampleRelease(3)
	r.DownloadURL = "https://downloads.example.test"
	r.FileLength = int64(len(data))
	r.Hashes = []fileHash{{hex.EncodeToString(sum[:]), 1}}
	apiServer := mockClient(func(w http.ResponseWriter, req *http.Request) {
		sendPage(w, 0, 1, []release{r})
	})
	api := curseForge{base: "https://api.example.test", key: "secret", client: apiServer, downloads: s}
	cfg := config{AddonsDir: dir, Addons: []addon{{"Addon", 13501}}}
	lock := filepath.Join(root, "addons.lock.json")
	var out bytes.Buffer
	runUpdate := func(dry bool, path string) error {
		out.Reset()
		return update(context.Background(), api, cfg, path, dry, &out)
	}
	if err := runUpdate(true, lock); err != nil || downloads != 0 || !strings.Contains(out.String(), "Would install") {
		t.Fatalf("dry run failed: %v, %q, %d downloads", err, out.String(), downloads)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("dry run created a lock: %v", err)
	}
	checkContents(t, toc, "old")

	if err := runUpdate(false, lock); err != nil {
		t.Fatal(err)
	}
	checkContents(t, toc, "new files")
	checkContents(t, settings, "settings")
	checkContents(t, unrelated, "unrelated")
	checkContents(t, filepath.Join(dir, "Addon_Module", "Addon_Module_Mainline.toc"), "new files")
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	state, err := loadLock(lock, canonical)
	if err != nil || state.Projects[13501].FileID != 3 || state.Projects[13501].Version != "3" {
		t.Fatalf("unexpected lock: %+v, %v", state, err)
	}

	if err := runUpdate(false, lock); err != nil || downloads != 1 || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("skip failed: %v, %q, %d downloads", err, out.String(), downloads)
	}

	r.ID++
	r.Hashes[0].Value = strings.Repeat("0", 40)
	if err := runUpdate(false, lock); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch, got %v", err)
	}
	checkContents(t, toc, "new files")
}

func TestInstallRollsBackWhenLockCannotBeWritten(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "AddOns")
	toc := filepath.Join(dir, "Addon", "Addon.toc")
	put(t, toc, []byte("old"))
	data := zipBytes(t, zip.FileHeader{Name: "Addon/Addon.toc"}, zip.FileHeader{Name: "New/New.toc"})
	digest := sha1.Sum(data)
	server := mockClient(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write(data)
	})
	r := exampleRelease(2)
	r.DownloadURL, r.FileLength = "https://downloads.example.test", int64(len(data))
	r.Hashes = []fileHash{{hex.EncodeToString(digest[:]), 1}}
	state := lockFile{AddonsDir: dir, Projects: map[int]installed{}}
	err := install(context.Background(), curseForge{downloads: server}, r, "2", state, filepath.Join(root, "missing", "addons.lock.json"))
	if err == nil || !strings.Contains(err.Error(), "write addons.lock.json") || len(state.Projects) != 0 {
		t.Fatalf("expected rolled-back lock failure, got %v and %+v", err, state)
	}
	checkContents(t, toc, "old")
	if _, err := os.Stat(filepath.Join(dir, "New")); !os.IsNotExist(err) {
		t.Fatalf("unexpected new module: %v", err)
	}
}

func TestLoadDefaultConfig(t *testing.T) {
	cfg, err := loadConfig("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := []int{13501, 3358, 314994, 489, 61284}
	if cfg.AddonsDir != "/Applications/World of Warcraft/_retail_/Interface/AddOns/" || len(cfg.Addons) != len(want) {
		t.Fatalf("invalid defaults: %+v", cfg)
	}
	for i, id := range want {
		if cfg.Addons[i].ID != id {
			t.Errorf("addon %d project ID: got %d, want %d", i, cfg.Addons[i].ID, id)
		}
	}
}
