package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	incus "github.com/lxc/incus/v7/client"
)

func init() {
	addOp("files-push", "writes a file, directory or symlink inside an instance: name (the instance), path (absolute, inside it), and the content as content (text), content_base64 or source (a file on this server's machine); optional uid, gid, mode (octal), type (file, directory or symlink; a symlink's target is its content), append. Counts as exec. To read a file use incus_get on /1.0/instances/<name>/files?path=<path>.", buildFilesPush)
}

func buildFilesPush(d *Deps, in opIn) (*step, error) {
	srv := d.project(in.Project)
	if _, _, err := getInstance(srv, in.Name); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(in.Path, "/") {
		return nil, fmt.Errorf("path must be absolute inside the instance, got %q", in.Path)
	}
	ftype := in.Type
	if ftype == "" {
		ftype = "file"
	}
	if ftype != "file" && ftype != "directory" && ftype != "symlink" {
		return nil, fmt.Errorf("type must be file, directory or symlink, got %q", in.Type)
	}
	mode := -1
	if in.Mode != "" {
		m, err := strconv.ParseUint(in.Mode, 8, 32)
		if err != nil || m > 0o7777 {
			return nil, fmt.Errorf("mode must be octal permissions like 0644, got %q", in.Mode)
		}
		mode = int(m)
	}
	args := incus.InstanceFileArgs{UID: -1, GID: -1, Mode: mode, Type: ftype}
	if in.UID != nil {
		args.UID = *in.UID
	}
	if in.GID != nil {
		args.GID = *in.GID
	}
	if in.Append {
		args.WriteMode = "append"
	}

	raw, hasRaw, err := rawContent(in)
	if err != nil {
		return nil, err
	}
	changes := map[string]any{"path": in.Path, "type": ftype}
	if in.UID != nil {
		changes["uid"] = *in.UID
	}
	if in.GID != nil {
		changes["gid"] = *in.GID
	}
	if in.Mode != "" {
		changes["mode"] = in.Mode
	}
	if in.Append {
		changes["append"] = true
	}

	var src string
	var srcSize int64
	var srcSum string
	switch {
	case ftype == "directory":
		if hasRaw || in.Source != "" {
			return nil, errors.New("a directory takes no content or source")
		}
	case hasRaw && in.Source != "":
		return nil, errors.New("send content, content_base64 or source, only one")
	case hasRaw:
		changes["content"] = contentInfo(raw)
	case in.Source != "":
		if src, err = resolveSource(d.Cfg.SourceDir, d.Cfg.StateDir, in.Source); err != nil {
			return nil, err
		}
		fi, err := os.Stat(src)
		if err != nil {
			return nil, fmt.Errorf("source: %w", err)
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("source %s is not a regular file", src)
		}
		if srcSize, srcSum, err = hashFile(src); err != nil {
			return nil, fmt.Errorf("source: %w", err)
		}
		changes["source"] = map[string]any{"path": src, "bytes": srcSize, "sha256": srcSum}
	default:
		if ftype == "symlink" {
			return nil, errors.New("a symlink needs its target as content")
		}
		raw, hasRaw = []byte{}, true // an empty file
		changes["content"] = contentInfo(raw)
	}

	return &step{
		Target: in.Name + ":" + in.Path, Kind: kindExec,
		Summary: fmt.Sprintf("write %s %s in %s", ftype, in.Path, in.Name),
		Changes: changes,
		run: func(_ context.Context) (map[string]any, error) {
			a := args
			switch {
			case hasRaw:
				a.Content = bytes.NewReader(raw)
			case src != "":
				f, err := os.Open(src) //nolint:gosec // G304: the source the approved plan names, checked by hash below
				if err != nil {
					return nil, fmt.Errorf("source: %w", err)
				}
				defer f.Close()
				size, sum, err := hashReader(f)
				if err != nil {
					return nil, fmt.Errorf("source: %w", err)
				}
				if size != srcSize || sum != srcSum {
					return nil, fmt.Errorf("source %s changed after the plan (sha256 %s, planned %s); make a new plan", src, sum, srcSum)
				}
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					return nil, err
				}
				a.Content = f
			}
			if err := srv.CreateInstanceFile(in.Name, in.Path, a); err != nil {
				return nil, fail("write "+in.Path+" in "+in.Name, err)
			}
			return map[string]any{"instance": in.Name, "path": in.Path, "type": ftype}, nil
		},
	}, nil
}

// resolveSource returns the real path of a files-push source after checking it lies inside the
// source directory (INCUS_MCP_SOURCE_DIR, default <state>/files). Symlinks are resolved first, so
// a link out of the directory, to the client key or to anything else, is refused.
func resolveSource(sourceDir, stateDir, source string) (string, error) {
	if sourceDir == "" && stateDir != "" {
		sourceDir = filepath.Join(stateDir, "files")
	}
	if sourceDir == "" {
		return "", errors.New("source needs INCUS_MCP_SOURCE_DIR (or a state directory) to be set")
	}
	root, err := filepath.EvalSymlinks(sourceDir)
	if err != nil {
		return "", fmt.Errorf("source directory %s: %w", sourceDir, err)
	}
	if root, err = filepath.Abs(root); err != nil {
		return "", err
	}
	src, err := filepath.Abs(source)
	if err != nil {
		return "", err
	}
	if src, err = filepath.EvalSymlinks(src); err != nil {
		return "", fmt.Errorf("source: %w", err)
	}
	if rel, err := filepath.Rel(root, src); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("source must be inside %s (INCUS_MCP_SOURCE_DIR); the client key and other local files are never pushed", root)
	}
	return src, nil
}
