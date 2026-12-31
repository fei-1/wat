package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"
)

const (
	pageSize = 1024
	maxKeys  = 3 // 刻意降低扇出，几次插入就能观察分裂。
	maxRows  = 256
	maxRow   = 320
	magic    = "LEAFLAB1"
)

var errFormat = errors.New("表文件格式或索引结构异常，未写入数据")

type page struct {
	ID       int     `json:"id"`
	Leaf     bool    `json:"leaf"`
	Keys     []int64 `json:"keys"`
	Children []int   `json:"children,omitempty"`
	Rows     [][]any `json:"rows,omitempty"`
	Next     int     `json:"next,omitempty"`
	Hex      string  `json:"hex,omitempty"`
	Used     int     `json:"used"`
}

type table struct {
	Columns []Column `json:"columns"`
	Root    int      `json:"root"`
	Count   int      `json:"count"`
	Pages   []*page  `json:"-"`
	source  *pageSource
}

func (t *table) alloc(leaf bool) *page {
	p := &page{ID: len(t.Pages), Leaf: leaf, Keys: []int64{}}
	t.Pages = append(t.Pages, p)
	return p
}

// 页头：类型 1B、键数 1B、后继叶页号 4B。以小端序存储整数。
func encodeRow(row []any) []byte {
	var buf []byte
	for _, v := range row {
		switch value := v.(type) {
		case int64:
			buf = binary.LittleEndian.AppendUint32(buf, uint32(value))
		case string:
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(value)))
			buf = append(buf, value...)
		}
	}
	return buf
}

func (p *page) encode() []byte {
	buf := []byte{'B', byte(len(p.Keys))}
	buf = binary.LittleEndian.AppendUint32(buf, uint32(p.Next))
	if p.Leaf {
		buf[0] = 'L'
		for _, row := range p.Rows {
			buf = append(buf, encodeRow(row)...)
		}
	} else {
		for i, id := range p.Children {
			if i > 0 {
				buf = binary.LittleEndian.AppendUint32(buf, uint32(p.Keys[i-1]))
			}
			buf = binary.LittleEndian.AppendUint32(buf, uint32(id))
		}
	}
	return buf
}

// 事件只复制变化的页；旧切片不能跟随下一次插入一起改变。行值写入后不再修改。
func (p *page) snapshot() page {
	out := *p
	out.Keys = slices.Clone(p.Keys)
	out.Children = slices.Clone(p.Children)
	out.Rows = slices.Clone(p.Rows)
	buf := p.encode()
	out.Used = len(buf)
	out.Hex = hex.EncodeToString(buf)
	return out
}

func (t *table) decodePage(id int, data []byte) error {
	if (data[0] != 'L' && data[0] != 'B') || data[1] > maxKeys {
		return errFormat
	}
	p := &page{ID: id, Leaf: data[0] == 'L', Keys: []int64{}}
	t.Pages[id] = p
	n := int(data[1])
	p.Next = int(binary.LittleEndian.Uint32(data[2:]))
	r := bytes.NewReader(data[6:])
	read := func(v any) bool { return binary.Read(r, binary.LittleEndian, v) == nil }
	if !p.Leaf {
		for i := 0; i <= n; i++ {
			var child uint32
			var key int32
			if i > 0 {
				if !read(&key) {
					return errFormat
				}
				p.Keys = append(p.Keys, int64(key))
			}
			if !read(&child) {
				return errFormat
			}
			p.Children = append(p.Children, int(child))
		}
		return nil
	}
	for i := 0; i < n; i++ {
		start := r.Len()
		var row []any
		for _, col := range t.Columns {
			switch col.Type {
			case "INT":
				var x int32
				if !read(&x) {
					return errFormat
				}
				row = append(row, int64(x))
			case "TEXT":
				var size uint16
				if !read(&size) || int(size) > r.Len() {
					return errFormat
				}
				text := make([]byte, size)
				if _, err := io.ReadFull(r, text); err != nil || !utf8.Valid(text) {
					return errFormat
				}
				row = append(row, string(text))
			}
		}
		if start-r.Len() > maxRow {
			return errFormat
		}
		p.Keys = append(p.Keys, row[0].(int64))
		p.Rows = append(p.Rows, row)
	}
	return nil
}

func (t *table) load(path string) error {
	if err := t.open(path, nil, nil); err != nil {
		return err
	}
	defer t.source.file.Close()
	return t.materialize()
}

func (t *table) open(path string, pool *bufferPool, r *result) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size()%pageSize != 0 ||
		info.Size() < 2*pageSize || info.Size() > 2*maxRows*pageSize {
		return errFormat
	}
	size := int(info.Size() / pageSize)
	t.source = &pageSource{file: f, info: info, pool: pool, trace: r, referenced: make([]bool, size)}
	if pool != nil {
		pool.invalidate(r.AST.Table, info)
		r.Start = pool.keys()
		if r.AST.Kind != "SELECT" {
			t.source.original = make([]*block, size)
		}
	}
	buf, err := t.source.read(0)
	if err != nil {
		return err
	}
	if string(buf[:8]) != magic {
		return errFormat
	}
	length := int(binary.LittleEndian.Uint16(buf[8:]))
	if length > pageSize-10 || json.Unmarshal(buf[10:10+length], t) != nil ||
		len(t.Columns) == 0 || len(t.Columns) > 6 || t.Columns[0].Type != "INT" ||
		t.Root < 1 || t.Root >= size || t.Count < 0 || t.Count > maxRows {
		return errFormat
	}
	names := make(map[string]bool)
	for _, col := range t.Columns {
		if col.Name == "" || names[col.Name] || (col.Type != "INT" && col.Type != "TEXT") {
			return errFormat
		}
		names[col.Name] = true
	}
	t.Pages = make([]*page, size) // 只分配指针，P0 为表头，其他页第一次访问时解码。
	return nil
}

// 未修改的页复用原块。脏块只属于本次语句，不能在提交前被其他查询命中。
func (t *table) prepare() ([]*block, []int, error) {
	if err := t.validate(); err != nil {
		return nil, nil, err
	}
	meta, err := json.Marshal(t)
	if err != nil || len(meta) > pageSize-10 {
		return nil, nil, errFormat
	}
	header := binary.LittleEndian.AppendUint16([]byte(magic), uint16(len(meta)))
	image := make([]*block, len(t.Pages))
	var dirty []int
	for i, p := range t.Pages {
		buf := new(block)
		if i == 0 {
			copy(buf[:], append(header, meta...))
		} else {
			raw := p.encode()
			if len(raw) > pageSize {
				return nil, nil, fmt.Errorf("P%d 超出页容量", i)
			}
			copy(buf[:], raw)
		}
		if t.source != nil && i < len(t.source.original) && *t.source.original[i] == *buf {
			image[i] = t.source.original[i]
		} else {
			image[i] = buf
			dirty = append(dirty, i)
		}
	}
	return image, dirty, nil
}

// 原子替换需要完整的新文件，干净页也要复制；不能把脏页数当作文件写入次数。
func store(path string, image []*block) (os.FileInfo, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".leaf-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	for _, buf := range image {
		if _, err := f.Write(buf[:]); err != nil {
			f.Close()
			return nil, err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	info, err := f.Stat()
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}
	return info, os.Rename(f.Name(), path)
}
