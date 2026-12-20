package localops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	fileReadMax = 16 * 1024 * 1024
	listMax     = 2000
)

type fileItem struct {
	Path  string `json:"path"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
}

func statOf(abs string, info fs.FileInfo) fileItem {
	kind := "other"
	m := info.Mode()
	switch {
	case m.IsDir():
		kind = "dir"
	case m&os.ModeSymlink != 0:
		kind = "link"
	case m.IsRegular():
		kind = "file"
	}
	return fileItem{
		Path:  abs,
		Type:  kind,
		Size:  info.Size(),
		Mtime: info.ModTime().UTC().Format(time.RFC3339),
	}
}

func mapFSErr(err error) error {
	if err == nil {
		return nil
	}
	var le *Error
	if errors.As(err, &le) {
		return le
	}
	code := "FS_ERROR"
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = "NOT_FOUND"
	case errors.Is(err, fs.ErrPermission):
		code = "PERM_DENIED"
	case errors.Is(err, fs.ErrExist):
		code = "EXISTS"
	}
	return newErr(code, err.Error())
}

// FileOp executes stat / list / read / write / mkdir / delete / move / copy
// within the configured FileMode boundaries.
func (s *Service) FileOp(_ context.Context, params map[string]any) (map[string]any, error) {
	cfg := s.Config()
	if cfg.FileMode == ModeOff {
		return nil, newErr("FULL_OFF", "这台电脑没有打开本地文件读写能力。请在 Pinky 设置中开启（工作区模式或完全模式），或运行 pinky vcorp localops workspace|full。")
	}
	action := strings.TrimSpace(strParam(params["action"]))
	rawPath := strParam(params["path"])
	if ws := strings.TrimSpace(strParam(params["workspace"])); ws != "" && !filepath.IsAbs(rawPath) && !strings.HasPrefix(rawPath, ws) {
		if rawPath == "" {
			rawPath = ws
		} else {
			rawPath = ws + "/" + strings.TrimPrefix(strings.ReplaceAll(rawPath, `\`, "/"), "/")
		}
	}
	checkSens := cfg.FileMode == ModeWorkspace && (action == "read" || action == "write" || action == "copy" || action == "move" || action == "delete")
	abs, ws, err := ResolvePath(rawPath, cfg.FileMode, cfg.Workspaces, action == "list", checkSens)
	if err != nil {
		return nil, err
	}

	switch action {
	case "stat":
		st, err := os.Lstat(abs)
		if err != nil {
			return nil, mapFSErr(err)
		}
		item := statOf(abs, st)
		b, _ := json.Marshal(item)
		return map[string]any{"text": string(b), "path": item.Path, "type": item.Type, "size": item.Size, "mtime": item.Mtime}, nil

	case "list":
		depth := intParam(params["depth"], 1)
		if depth < 1 {
			depth = 1
		}
		if depth > 6 {
			depth = 6
		}
		var items []fileItem
		more := false
		var walk func(dir string, d int) error
		walk = func(dir string, d int) error {
			ents, err := os.ReadDir(dir)
			if err != nil {
				if dir == abs {
					return err
				}
				return nil
			}
			for _, e := range ents {
				if len(items) >= listMax {
					more = true
					return nil
				}
				full := filepath.Join(dir, e.Name())
				st, lerr := os.Lstat(full)
				if lerr != nil {
					items = append(items, fileItem{Path: full, Type: "unknown"})
					continue
				}
				items = append(items, statOf(full, st))
				if e.IsDir() && d < depth {
					if err := walk(full, d+1); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walk(abs, 1); err != nil {
			return nil, mapFSErr(err)
		}
		lines := make([]string, 0, len(items)+1)
		for _, it := range items {
			prefix := "-"
			if it.Type == "dir" {
				prefix = "d"
			}
			lines = append(lines, fmt.Sprintf("%s %10d  %s  %s", prefix, it.Size, it.Mtime, it.Path))
		}
		if more {
			lines = append(lines, fmt.Sprintf("…（超过 %d 项，没列完）", listMax))
		}
		return map[string]any{
			"text":  strings.Join(lines, "\n"),
			"path":  abs,
			"count": len(items),
			"more":  more,
		}, nil

	case "read":
		st, err := os.Stat(abs)
		if err != nil {
			return nil, mapFSErr(err)
		}
		if st.IsDir() {
			return nil, newErr("IS_DIR", fmt.Sprintf(`%s 是目录：用 action:"list"`, abs))
		}
		if !st.Mode().IsRegular() {
			return nil, newErr("FS_ERROR", fmt.Sprintf("%s 不是普通文件", abs))
		}
		offset := int64(intParam(params["offset"], 0))
		if offset < 0 {
			offset = 0
		}
		length := intParam(params["length"], fileReadMax)
		if length < 0 {
			length = 0
		}
		if length > fileReadMax {
			length = fileReadMax
		}
		f, err := os.Open(abs)
		if err != nil {
			return nil, mapFSErr(err)
		}
		defer f.Close()
		remain := st.Size() - offset
		if remain < 0 {
			remain = 0
		}
		toRead := int64(length)
		if remain < toRead {
			toRead = remain
		}
		buf := make([]byte, toRead)
		n := 0
		if toRead > 0 {
			n, err = f.ReadAt(buf, offset)
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, mapFSErr(err)
			}
			buf = buf[:n]
		}
		enc := "utf8"
		if strParam(params["encoding"]) == "base64" {
			enc = "base64"
		}
		more := offset+int64(n) < st.Size()
		if enc == "base64" {
			return map[string]any{
				"text":     fmt.Sprintf("（base64，%d 字节）", n),
				"content":  base64.StdEncoding.EncodeToString(buf),
				"path":     abs,
				"size":     st.Size(),
				"offset":   offset,
				"bytes":    n,
				"more":     more,
				"encoding": enc,
			}, nil
		}
		return map[string]any{
			"text":     string(buf),
			"path":     abs,
			"size":     st.Size(),
			"offset":   offset,
			"bytes":    n,
			"more":     more,
			"encoding": enc,
		}, nil

	case "write":
		if params["content"] == nil {
			return nil, newErr("BAD_PARAMS", "write 要给 content")
		}
		rawContent := strParam(params["content"])
		var data []byte
		if strParam(params["encoding"]) == "base64" {
			data, err = base64.StdEncoding.DecodeString(rawContent)
			if err != nil {
				return nil, newErr("BAD_PARAMS", "base64 内容不合法："+err.Error())
			}
		} else {
			data = []byte(rawContent)
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return nil, mapFSErr(err)
		}
		appendMode, _ := params["append"].(bool)
		if appendMode {
			f, err := os.OpenFile(abs, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				return nil, mapFSErr(err)
			}
			_, werr := f.Write(data)
			cerr := f.Close()
			if werr != nil {
				return nil, mapFSErr(werr)
			}
			if cerr != nil {
				return nil, mapFSErr(cerr)
			}
		} else {
			if err := os.WriteFile(abs, data, 0o644); err != nil {
				return nil, mapFSErr(err)
			}
		}
		res := map[string]any{"path": abs, "bytes": len(data), "appended": appendMode}
		b, _ := json.Marshal(res)
		res["text"] = string(b)
		return res, nil

	case "mkdir":
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return nil, mapFSErr(err)
		}
		res := map[string]any{"path": abs}
		b, _ := json.Marshal(res)
		res["text"] = string(b)
		return res, nil

	case "delete":
		if ws != nil {
			if realRoot, rerr := canonicalPath(ws.Path); rerr == nil && realRoot == abs {
				return nil, newErr("PERM_DENIED", "不能删除授权工作区根目录本身")
			}
		}
		rec, _ := params["recursive"].(bool)
		if rec {
			err = os.RemoveAll(abs)
		} else {
			err = os.Remove(abs)
		}
		if err != nil {
			return nil, mapFSErr(err)
		}
		res := map[string]any{"path": abs, "deleted": true}
		b, _ := json.Marshal(res)
		res["text"] = string(b)
		return res, nil

	case "move", "copy":
		toRaw := strParam(params["to"])
		if toRaw == "" {
			return nil, newErr("BAD_PARAMS", fmt.Sprintf("%s 要给 to", action))
		}
		toAbs, _, err := ResolvePath(toRaw, cfg.FileMode, cfg.Workspaces, false, cfg.FileMode == ModeWorkspace)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(toAbs), 0o755); err != nil {
			return nil, mapFSErr(err)
		}
		if action == "move" {
			if err := os.Rename(abs, toAbs); err != nil {
				return nil, mapFSErr(err)
			}
		} else {
			overwrite, _ := params["overwrite"].(bool)
			if err := copyPath(abs, toAbs, overwrite); err != nil {
				return nil, mapFSErr(err)
			}
		}
		res := map[string]any{"from": abs, "to": toAbs}
		b, _ := json.Marshal(res)
		res["text"] = string(b)
		return res, nil

	default:
		return nil, newErr("BAD_PARAMS", "file 的 action 只认 stat / list / read / write / mkdir / delete / move / copy")
	}
}

func copyPath(src, dst string, overwrite bool) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !overwrite {
		if _, err := os.Stat(dst); err == nil {
			return fs.ErrExist
		}
	}
	if info.IsDir() {
		if err := os.MkdirAll(dst, info.Mode()); err != nil {
			return err
		}
		ents, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if err := copyPath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), overwrite); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
