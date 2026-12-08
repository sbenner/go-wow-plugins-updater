package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxExtractedBytes = 1 << 30

var moduleName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func validModule(name string) bool {
	return moduleName.MatchString(name) && !strings.HasSuffix(name, ".")
}

func isModuleTOC(module, file string) bool {
	module, file = strings.ToLower(module), strings.ToLower(file)
	return file == module+".toc" || (strings.HasSuffix(file, ".toc") &&
		(strings.HasPrefix(file, module+"_") || strings.HasPrefix(file, module+"-")))
}

func extractArchive(archive, dest string) ([]string, error) {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	if len(z.File) > 50000 {
		return nil, errors.New("ZIP contains too many entries")
	}
	var total uint64
	paths := make(map[string]string)
	modules := make(map[string]bool)
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") || !filepath.IsLocal(name) {
			return nil, fmt.Errorf("unsafe ZIP path %q", f.Name)
		}
		mode := f.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return nil, fmt.Errorf("unsupported ZIP entry type for %q", f.Name)
		}
		parts := strings.Split(name, "/")
		for _, part := range parts {
			if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
				return nil, fmt.Errorf("unsafe ZIP path %q", f.Name)
			}
		}
		root := parts[0]
		if root == "__MACOSX" || strings.HasPrefix(root, ".") || (len(parts) == 1 && !mode.IsDir()) {
			continue
		}
		if !validModule(root) {
			return nil, fmt.Errorf("invalid addon directory %q", root)
		}
		for i := range parts {
			subpath := strings.Join(parts[:i+1], "/")
			key := strings.ToLower(subpath)
			if stored, ok := paths[key]; ok && stored != subpath {
				return nil, fmt.Errorf("case-conflicting ZIP entry %q", f.Name)
			}
			paths[key] = subpath
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !modules[root] {
			modules[root] = len(parts) == 2 && mode.IsRegular() && isModuleTOC(root, parts[1])
		}
		if mode.IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return nil, err
			}
			continue
		}
		if f.UncompressedSize64 > maxExtractedBytes-total {
			return nil, errors.New("ZIP exceeds extraction size limit")
		}
		total += f.UncompressedSize64
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return nil, err
		}
		if err := extractFile(f, target); err != nil {
			return nil, fmt.Errorf("extract %q: %w", f.Name, err)
		}
	}
	names := make([]string, 0, len(modules))
	for name, hasTOC := range modules {
		if !hasTOC {
			return nil, fmt.Errorf("archive folder %q has no matching addon TOC", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("archive contains no addon folders")
	}
	sort.Strings(names)
	return names, nil
}

func extractFile(entry *zip.File, target string) error {
	in, err := entry.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, io.LimitReader(in, int64(entry.UncompressedSize64)+1))
	return errors.Join(copyErr, out.Close())
}
