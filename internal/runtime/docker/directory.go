package docker

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"path"

	"github.com/ojoti/mianyuDocker/internal/model"
)

// Reuse the workspace-only reader, including its path, symlink and file size checks.
func (e containerExec) zipDirectory(ctx context.Context, root string) (*model.ToolResult, error) {
	var buf bytes.Buffer
	z := zip.NewWriter(&boundedWriter{&buf, model.ToolFileLimit})
	left, entries := 8<<20, 0
	dirs := []string{""}
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		items, err := e.files(ctx, model.ToolRequest{Kind: "FILES", Path: path.Join(root, dir)})
		if err != nil {
			return nil, err
		}
		for _, f := range items.Files {
			entries++
			name := path.Join(dir, f.Name)
			target := path.Join(root, name)
			if entries > 128 || !model.ToolPathValid(target) || !model.ToolPathValid(name) {
				return nil, errors.New("directory exceeds ZIP limits")
			}
			if f.Dir {
				dirs = append(dirs, name)
				if _, err = z.Create(name + "/"); err != nil {
					return nil, err
				}
				continue
			}
			if f.Size > int64(left) {
				return nil, errors.New("directory too large")
			}
			data, err := e.files(ctx, model.ToolRequest{Kind: "READ", Path: target})
			if err != nil {
				return nil, err
			}
			left -= len(data.Data)
			if left < 0 {
				return nil, errors.New("directory too large")
			}
			dst, err := z.Create(name)
			if err != nil {
				return nil, err
			}
			if _, err = dst.Write(data.Data); err != nil {
				return nil, err
			}
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return &model.ToolResult{Data: buf.Bytes()}, nil
}
