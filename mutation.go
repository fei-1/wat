package main

import (
	"fmt"
	"slices"
)

// query 已把旧行按主键顺序复制到 Rows。先确定整个目标集合，再写入，
// 所以改变 WHERE 涉及的列或重排叶页都不会改变这次语句的匹配范围。
func (t *table) mutate(r *result) error {
	if r.AST.Kind == "DELETE" {
		for _, row := range r.Rows {
			t.remove(row[0].(int64), r)
		}
		t.pack(r)
		return nil
	}
	indices := make([]int, len(r.AST.Set))
	for i, a := range r.AST.Set {
		col := slices.Index(r.Fields, a.Field)
		if col < 0 {
			return fmt.Errorf("没有列 %s", a.Field)
		}
		if err := checkType(t.Columns[col], a.Value); err != nil {
			return err
		}
		if col == 0 && len(r.Rows) > 1 {
			return fmt.Errorf("不能把多行更新为同一个主键 %v", a.Value)
		}
		indices[i] = col
	}
	r.Before = r.Rows
	r.Rows = make([][]any, len(r.Before))
	for i, old := range r.Before {
		row := slices.Clone(old)
		for j, index := range indices {
			row[index] = r.AST.Set[j].Value
		}
		if err := t.checkRow(row); err != nil {
			return fmt.Errorf("主键 %v：%w", old[0], err)
		}
		r.Rows[i] = row
	}
	for i, old := range r.Before {
		key, row := old[0].(int64), r.Rows[i]
		if row[0] != key {
			// 主键决定物理位置。删除和重新插入都在同一份内存副本上执行。
			r.add("tree", "迁移主键", fmt.Sprintf("%d → %v：先移除原键，再按新键插入。", key, row[0]))
			t.remove(key, r)
			if err := t.insert(row, r); err != nil {
				return err
			}
			t.pack(r)
			continue
		}
		p := t.Pages[t.Root]
		for !p.Leaf {
			p = t.Pages[p.Children[p.branch(key)]]
		}
		pos, _ := slices.BinarySearch(p.Keys, key)
		p.Rows[pos] = row // 替换整行，保留历史快照中的旧值。
		r.change("更新记录", fmt.Sprintf("主键 %d 不变，替换 P%d 中第 %d 行，索引无需调整。", key, p.ID, pos+1), t, p)
	}
	return nil
}

// 删除已命中的键，沿父路径向上修复下溢。最后一行删除后仍保留一个空根叶页。
func (t *table) remove(key int64, r *result) {
	root := t.Pages[t.Root]
	t.removeAt(root, key, r)
	t.Count--
	if !root.Leaf && len(root.Children) == 1 {
		t.Root = root.Children[0]
		t.Pages[root.ID] = nil
		r.change("根页收缩", fmt.Sprintf("P%d 只剩一个子页，提升 P%d 为根，树高减一。", root.ID, t.Root), t, t.Pages[t.Root]).Removed = root.ID
	}
}

func (t *table) removeAt(p *page, key int64, r *result) {
	if p.Leaf {
		i, _ := slices.BinarySearch(p.Keys, key)
		p.Keys = slices.Delete(p.Keys, i, i+1)
		p.Rows = slices.Delete(p.Rows, i, i+1)
		detail := fmt.Sprintf("P%d 移除主键 %d，剩余 %d 条记录。", p.ID, key, len(p.Keys))
		if p.ID != t.Root && p.short() {
			detail += "非根叶页至少需要 2 条，检查同父兄弟页。"
		}
		r.change("删除记录", detail, t, p)
		return
	}
	i := p.branch(key)
	child := t.Pages[p.Children[i]]
	t.removeAt(child, key, r)
	if child.short() {
		t.rebalance(p, i, r)
	} else if t.refreshKeys(p) {
		r.change("更新分隔键", fmt.Sprintf("右子树最小键改变，同步 P%d 的分隔键。", p.ID), t, p)
	}
}

// 非根叶页需至少两条记录，非根内部页需至少两个子页。
func (p *page) entries() int {
	if p.Leaf {
		return len(p.Rows)
	}
	return len(p.Children)
}

func (p *page) short() bool { return p.entries() < 2 }

// 内部键只取决于子树的首键；借页和合并后按同一条规则更新，避免分隔键过期。
func (t *table) refreshKeys(p *page) bool {
	keys := make([]int64, 0, len(p.Children)-1)
	for _, id := range p.Children[1:] {
		node := t.Pages[id]
		for !node.Leaf {
			node = t.Pages[node.Children[0]]
		}
		keys = append(keys, node.Keys[0])
	}
	changed := !slices.Equal(p.Keys, keys)
	p.Keys = keys
	return changed
}

func (t *table) rebalance(parent *page, index int, r *result) {
	child := t.Pages[parent.Children[index]]
	kind := "内部页"
	if child.Leaf {
		kind = "叶页"
	}
	// 优先借左兄弟末项，其次借右兄弟首项；内部页搬的是子树指针。
	for _, side := range []int{index - 1, index + 1} {
		if side < 0 || side >= len(parent.Children) {
			continue
		}
		donor := t.Pages[parent.Children[side]]
		if donor.entries() <= 2 {
			continue
		}
		from, to, direction := 0, child.entries(), "右"
		if side < index {
			from, to, direction = donor.entries()-1, 0, "左"
		}
		if child.Leaf {
			child.Keys = slices.Insert(child.Keys, to, donor.Keys[from])
			child.Rows = slices.Insert(child.Rows, to, donor.Rows[from])
			donor.Keys = slices.Delete(donor.Keys, from, from+1)
			donor.Rows = slices.Delete(donor.Rows, from, from+1)
		} else {
			child.Children = slices.Insert(child.Children, to, donor.Children[from])
			donor.Children = slices.Delete(donor.Children, from, from+1)
			t.refreshKeys(child)
			t.refreshKeys(donor)
		}
		t.refreshKeys(parent)
		r.change(kind+"借位", fmt.Sprintf("P%d 从%s兄弟 P%d 借一项，更新父页 P%d 的分隔键。", child.ID, direction, donor.ID, parent.ID), t, child, donor, parent)
		return
	}

	// 两边都不能借：保留左页、回收右页，并从父节点移除右边的指针。
	left := max(0, index-1)
	a, b := t.Pages[parent.Children[left]], t.Pages[parent.Children[left+1]]
	if a.Leaf {
		a.Keys = append(a.Keys, b.Keys...)
		a.Rows = append(a.Rows, b.Rows...)
		a.Next = b.Next
	} else {
		a.Children = append(a.Children, b.Children...)
		t.refreshKeys(a)
	}
	parent.Children = slices.Delete(parent.Children, left+1, left+2)
	t.refreshKeys(parent)
	t.Pages[b.ID] = nil
	detail := fmt.Sprintf("兄弟页没有余量，将 P%d 并入 P%d。父页 P%d 还剩 %d 个子页。", b.ID, a.ID, parent.ID, len(parent.Children))
	r.change(kind+"合并", detail, t, a, parent).Removed = b.ID
}

// 文件格式以数组下标作为页号。整条语句结束后只整理一次空洞，同时修正全部引用。
func (t *table) pack(r *result) {
	ids := make([]int, len(t.Pages))
	live := []*page{nil}
	for id, p := range t.Pages[1:] {
		if p != nil {
			ids[id+1] = len(live)
			live = append(live, p)
		}
	}
	if len(live) == len(t.Pages) {
		return
	}
	freed := len(t.Pages) - len(live)
	t.Root, t.Pages = ids[t.Root], live
	for _, p := range live[1:] {
		p.ID, p.Next = ids[p.ID], ids[p.Next]
		for i, id := range p.Children {
			p.Children[i] = ids[id]
		}
	}
	s := r.change("整理页号", fmt.Sprintf("回收 %d 页，顺序重排存活页号并同步根、子页和叶链指针。", freed), t, live[1:]...)
	s.Page, s.Packed = t.Root, true
}
