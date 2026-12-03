package applayer

import (
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing/fstest"
)

// Platform returns the platform tree with the generated files of the packs in place of the
// files of the same path. A generated file of a pack in the platform tree of the source
// files, such as app-<name>.tf of the example pack, is not in the tree when the pack is not
// one of the packs. Each generated file is in a directory of the tree.
func Platform(packs []Installed, platform fs.FS) (fs.FS, error) {
	files, err := Files(packs, platform)
	if err != nil {
		return nil, err
	}
	generated := fstest.MapFS{}
	for name, data := range files {
		generated[name] = &fstest.MapFile{Data: data, Mode: 0o644}
	}
	return overlay{base: platform, generated: generated, layer: packs[0].Pack.Layer}, nil
}

// overlay is a file system with the files of generated in place of those of base, without
// the generated files of packs of base that generated does not have.
type overlay struct {
	base      fs.FS
	generated fstest.MapFS
	// layer is the layer of the packs.
	layer string
}

// hidden reports whether a file of base is a generated file of a pack that is not in
// generated.
func (o overlay) hidden(name string) bool {
	dir, file := path.Split(name)
	parts := strings.Split(strings.TrimSuffix(dir, "/"), "/")
	if len(parts) != 3 || parts[0] != "stacks" || parts[2] != o.layer || !isAppFile(file) {
		return false
	}
	_, ok := o.generated[name]
	return !ok
}

func (o overlay) Open(name string) (fs.File, error) {
	if _, ok := o.generated[name]; ok {
		return o.generated.Open(name)
	}
	if o.hidden(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	file, err := o.base.Open(name)
	if err != nil {
		return nil, err
	}
	dir, ok := file.(fs.ReadDirFile)
	if info, err := file.Stat(); !ok || err != nil || !info.IsDir() {
		return file, nil
	}
	return &overlayDir{ReadDirFile: dir, list: func() ([]fs.DirEntry, error) {
		return o.ReadDir(name)
	}}, nil
}

// overlayDir is an open directory of an overlay. It lists the entries of ReadDir.
type overlayDir struct {
	fs.ReadDirFile
	list    func() ([]fs.DirEntry, error)
	entries []fs.DirEntry
	listed  bool
}

func (d *overlayDir) ReadDir(count int) ([]fs.DirEntry, error) {
	if !d.listed {
		entries, err := d.list()
		if err != nil {
			return nil, err
		}
		d.entries, d.listed = entries, true
	}
	if count <= 0 {
		entries := d.entries
		d.entries = nil
		return entries, nil
	}
	if len(d.entries) == 0 {
		return nil, io.EOF
	}
	entries := d.entries[:min(count, len(d.entries))]
	d.entries = d.entries[len(entries):]
	return entries, nil
}

// ReadDir lists a directory of base, with the generated files of the directory in it and
// without the hidden files.
func (o overlay) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(o.base, name)
	if err != nil {
		return nil, err
	}
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
		return !e.IsDir() && o.hidden(path.Join(name, e.Name()))
	})
	added, err := fs.ReadDir(o.generated, name)
	if errors.Is(err, fs.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range added {
		if entry.IsDir() {
			continue
		}
		entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
			return e.Name() == entry.Name()
		})
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return entries, nil
}
