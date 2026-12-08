package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	retailType    = 517
	wowGame       = 1
	stableRelease = 1
	maxZipBytes   = 256 << 20
)

type fileHash struct {
	Value string
	Algo  int
}

type release struct {
	ID                   int
	ModID                int
	GameID               int
	IsAvailable          bool
	IsServerPack         bool
	IsEarlyAccessContent bool
	DisplayName          string
	FileName             string
	FileDate             time.Time
	ReleaseType          int
	DownloadURL          string
	FileLength           int64
	Hashes               []fileHash
	SortableGameVersions []struct{ GameVersionTypeID int }
}

type curseForge struct {
	base      string
	key       string
	client    *http.Client
	downloads *http.Client
}

func (c curseForge) get(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", c.key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("CurseForge %s returned HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(dst)
}

func (r release) eligible(project int) bool {
	if r.ID <= 0 || r.ModID != project || r.GameID != wowGame || !r.IsAvailable ||
		r.IsServerPack || r.IsEarlyAccessContent || r.ReleaseType != stableRelease ||
		r.FileDate.IsZero() || !strings.EqualFold(filepath.Ext(r.FileName), ".zip") {
		return false
	}
	for _, v := range r.SortableGameVersions {
		if v.GameVersionTypeID == retailType {
			return true
		}
	}
	return false
}

func (c curseForge) latest(ctx context.Context, project int) (release, error) {
	var best release
	const pageSize = 50
	for index := 0; index+pageSize <= 10000; {
		var page struct {
			Data       []release
			Pagination struct{ Index, ResultCount, TotalCount int }
		}
		path := fmt.Sprintf("/v1/mods/%d/files?gameVersionTypeId=%d&index=%d&pageSize=%d", project, retailType, index, pageSize)
		if err := c.get(ctx, path, &page); err != nil {
			return best, err
		}
		p := page.Pagination
		if p.Index != index || p.ResultCount != len(page.Data) || p.ResultCount > pageSize || p.TotalCount < index+p.ResultCount {
			return best, errors.New("inconsistent CurseForge file pagination")
		}
		for _, r := range page.Data {
			if r.eligible(project) && (r.FileDate.After(best.FileDate) || (r.FileDate.Equal(best.FileDate) && r.ID > best.ID)) {
				best = r
			}
		}
		index += p.ResultCount
		if index >= p.TotalCount {
			if best.ID == 0 {
				return best, errors.New("no available stable Retail ZIP found")
			}
			return best, nil
		}
		if p.ResultCount == 0 {
			return best, errors.New("empty CurseForge file page before end of results")
		}
	}
	return best, errors.New("CurseForge file history exceeds pagination limit")
}

func checksum(r release) (hash.Hash, []byte, error) {
	for _, algo := range []int{1, 2} {
		for _, entry := range r.Hashes {
			if entry.Algo != algo {
				continue
			}
			var digest hash.Hash
			if algo == 1 {
				digest = sha1.New()
			} else {
				digest = md5.New()
			}
			expected, err := hex.DecodeString(entry.Value)
			if err != nil || len(expected) != digest.Size() {
				return nil, nil, errors.New("malformed CurseForge checksum")
			}
			return digest, expected, nil
		}
	}
	return nil, nil, errors.New("CurseForge supplied no supported checksum")
}

func (c curseForge) download(ctx context.Context, r release, dest string) error {
	digest, expected, err := checksum(r)
	if err != nil {
		return err
	}
	if r.FileLength <= 0 || r.FileLength > maxZipBytes {
		return errors.New("invalid or oversized CurseForge ZIP")
	}
	link := r.DownloadURL
	if link == "" {
		var result struct{ Data string }
		path := fmt.Sprintf("/v1/mods/%d/files/%d/download-url", r.ModID, r.ID)
		if err := c.get(ctx, path, &result); err != nil {
			return fmt.Errorf("get official download URL: %w", err)
		}
		link = result.Data
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("CurseForge supplied no valid HTTPS download URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.downloads.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(io.MultiWriter(file, digest), io.LimitReader(resp.Body, r.FileLength+1))
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if n != r.FileLength {
		return errors.New("download length differs from CurseForge metadata")
	}
	if !bytes.Equal(digest.Sum(nil), expected) {
		return errors.New("download checksum mismatch")
	}
	return nil
}
