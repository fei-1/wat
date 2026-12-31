package main

import (
	"fmt"
	"io"
	"os"
	"slices"
)

const defaultCapacity = 5

type block [pageSize]byte

type pageKey struct {
	Table string `json:"table"`
	ID    int    `json:"id"`
}

type frame struct {
	key  pageKey
	info os.FileInfo
	data *block // 已提交的页镜像只读；修改使用语句私有的副本。
}

// 容量上限 16，切片从最近访问排到最久未访问。所有操作都在 db.mu 下进行。
type bufferPool struct {
	capacity int
	frames   []frame
}

func (b *bufferPool) reset(capacity int) {
	b.capacity = capacity
	b.frames = nil
}

func (b *bufferPool) keys() []pageKey {
	keys := make([]pageKey, len(b.frames))
	for i, f := range b.frames {
		keys[i] = f.key
	}
	return keys
}

func (b *bufferPool) invalidate(name string, current os.FileInfo) {
	b.frames = slices.DeleteFunc(b.frames, func(f frame) bool {
		return f.key.Table == name && (current == nil || !os.SameFile(f.info, current) ||
			f.info.Size() != current.Size() || !f.info.ModTime().Equal(current.ModTime()))
	})
}

// 轨迹只保存页标识，不持有已淘汰的缓冲帧。
type bufferEvent struct {
	Op      string    `json:"op"`
	ID      int       `json:"id"`
	Frames  []pageKey `json:"frames"`
	Evicted *pageKey  `json:"evicted,omitempty"`
	Dirty   []int     `json:"dirty,omitempty"`
}

func (b *bufferPool) read(file io.ReaderAt, info os.FileInfo, r *result, id int) (*block, error) {
	key := pageKey{r.AST.Table, id}
	event := &bufferEvent{ID: id}
	title := "缓存命中"
	detail := fmt.Sprintf("P%d 已在缓冲池中，移动到最近使用端，无需读文件。", id)
	i := slices.IndexFunc(b.frames, func(f frame) bool { return f.key == key })
	if i >= 0 {
		r.Hits++
		event.Op = "hit"
		hit := b.frames[i]
		copy(b.frames[1:i+1], b.frames[:i])
		b.frames[0] = hit
	} else {
		buf := new(block)
		if _, err := file.ReadAt(buf[:], int64(id)*pageSize); err != nil {
			return nil, err
		}
		r.Read++
		event.Op = "miss"
		title = "从文件读页"
		detail = fmt.Sprintf("P%d 未命中，从文件偏移 %d 读取 1 KiB 到缓冲池。", id, id*pageSize)
		if len(b.frames) == b.capacity {
			victim := b.frames[b.capacity-1].key
			event.Evicted = &victim
			r.Evictions++
			b.frames = b.frames[:b.capacity-1]
			detail += fmt.Sprintf("淘汰最久未用的 %s · P%d。", victim.Table, victim.ID)
		}
		b.frames = slices.Insert(b.frames, 0, frame{key, info, buf})
	}
	event.Frames = b.keys()
	r.Steps = append(r.Steps, step{Stage: "buffer", Title: title, Detail: detail, Buffer: event})
	return b.frames[0].data, nil
}

// 每次执行打开一个文件版本。读取走池；写语句额外保留原始块，以便原子替换而不重读。
type pageSource struct {
	file       *os.File
	info       os.FileInfo
	pool       *bufferPool
	trace      *result
	original   []*block
	referenced []bool
}

func (s *pageSource) read(id int) (*block, error) {
	if s.pool == nil {
		buf := new(block)
		_, err := s.file.ReadAt(buf[:], int64(id)*pageSize)
		return buf, err
	}
	buf, err := s.pool.read(s.file, s.info, s.trace, id)
	if err == nil && s.original != nil {
		s.original[id] = buf
	}
	return buf, err
}

func (t *table) fetch(id int) (*page, error) {
	if id <= 0 || id >= len(t.Pages) {
		return nil, errFormat
	}
	if p := t.Pages[id]; p != nil {
		return p, nil
	}
	buf, err := t.source.read(id)
	if err != nil {
		return nil, err
	}
	if err := t.decodePage(id, buf[:]); err != nil {
		return nil, err
	}
	p := t.Pages[id]
	if (p.Leaf && id == t.Root && (len(t.Pages) != 2 || len(p.Keys) != t.Count)) ||
		(p.Leaf && id != t.Root && p.short()) || (!p.Leaf && (len(p.Keys) == 0 || p.Next != 0)) ||
		p.Next >= len(t.Pages) || p.Next == id || p.Next == t.Root {
		return nil, errFormat
	}
	for i := 1; i < len(p.Keys); i++ {
		if p.Keys[i-1] >= p.Keys[i] {
			return nil, errFormat
		}
	}
	// 即使只读一条路径，也不能允许旁支指回祖先或多个父页指向同一子页。
	for _, child := range p.Children {
		if child <= 0 || child >= len(t.Pages) || child == id || child == t.Root || t.source.referenced[child] {
			return nil, errFormat
		}
		t.source.referenced[child] = true
	}
	if r := t.source.trace; r != nil {
		r.Initial = append(r.Initial, p.snapshot())
	}
	return p, nil
}

func (t *table) materialize() error {
	for id := 1; id < len(t.Pages); id++ {
		if _, err := t.fetch(id); err != nil {
			return err
		}
	}
	return t.validate()
}

// 只在临时文件同步、原子替换成功后更新驻留帧。已删除的尾页不再有效。
func (b *bufferPool) publish(name string, info os.FileInfo, image []*block) {
	b.frames = slices.DeleteFunc(b.frames, func(f frame) bool {
		return f.key.Table == name && f.key.ID >= len(image)
	})
	for i := range b.frames {
		f := &b.frames[i]
		if f.key.Table == name {
			f.info = info
			f.data = image[f.key.ID]
		}
	}
}

func (db *database) finishWrite(t *table, path string, r *result) error {
	image, dirty, err := t.prepare()
	if err != nil {
		return err
	}
	r.Dirty = len(dirty)
	if len(dirty) > 0 {
		r.Steps = append(r.Steps, step{
			Stage: "buffer", Title: "标记脏页",
			Detail: fmt.Sprintf("与原文件逐页比较，%d 个新增或变化的页在私有副本中等待提交。共享缓存仍是旧版本。", r.Dirty),
			Buffer: &bufferEvent{Op: "dirty", Frames: db.pool.keys(), Dirty: dirty},
		})
	}
	if r.Preview != "" {
		r.add("result", "预演完成", fmt.Sprintf("命中 %d 行，确认后表内将有 %d 行。预演副本已释放，未写入。", len(r.Rows), t.Count))
		return nil
	}
	if len(dirty) == 0 {
		r.add("result", "数据未变化", "匹配的行已是目标值，无需写回。")
		return nil
	}
	info, err := store(path, image)
	if err != nil {
		return err
	}
	db.pool.publish(r.AST.Table, info, image)
	r.Written = len(image)
	r.Steps = append(r.Steps, step{
		Stage: "write", Title: "同步并替换表文件",
		Detail: fmt.Sprintf("写入 %s.leaf：%d 个脏页 + %d 个未变页，共 %d 页。替换成功，同步已驻留的缓存页。", r.AST.Table, r.Dirty, r.Written-r.Dirty, r.Written),
		Buffer: &bufferEvent{Op: "flush", Frames: db.pool.keys()},
	})
	return nil
}
