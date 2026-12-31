package main

import (
	"fmt"
	"slices"
	"sort"
)

// 右子树的最小值是分隔键，等值查询走右边。
func (p *page) branch(key int64) int {
	return sort.Search(len(p.Keys), func(i int) bool { return p.Keys[i] > key })
}

func (t *table) validate() error {
	seen := make(map[int]bool)
	var last *page
	var level, count int
	var walk func(int, int) (int64, error)
	walk = func(id, depth int) (int64, error) {
		if id <= 0 || id >= len(t.Pages) || seen[id] {
			return 0, errFormat
		}
		seen[id] = true
		p := t.Pages[id]
		n := len(p.Keys)
		if n > maxKeys || !slices.IsSorted(p.Keys) || (n == 0 && !(id == t.Root && p.Leaf)) {
			return 0, errFormat
		}
		if p.Leaf {
			if n != len(p.Rows) || (id != t.Root && n < 2) {
				return 0, errFormat
			}
			if last != nil && (last.Next != id || level != depth || last.Keys[len(last.Keys)-1] >= p.Keys[0]) {
				return 0, errFormat
			}
			for i := 1; i < n; i++ {
				if p.Keys[i-1] == p.Keys[i] {
					return 0, errFormat
				}
			}
			last, level, count = p, depth, count+n
			if n == 0 {
				return 0, nil
			}
			return p.Keys[0], nil
		}
		if len(p.Children) != n+1 || p.Next != 0 {
			return 0, errFormat
		}
		var min int64
		for i, child := range p.Children {
			first, err := walk(child, depth+1)
			if err != nil || (i > 0 && p.Keys[i-1] != first) {
				return 0, errFormat
			}
			if i == 0 {
				min = first
			}
		}
		return min, nil
	}
	if _, err := walk(t.Root, 0); err != nil || last == nil || last.Next != 0 ||
		count != t.Count || count > maxRows || len(seen) != len(t.Pages)-1 {
		return errFormat
	}
	return nil
}

type split struct {
	key   int64
	right int
}

func (t *table) insert(row []any, log *result) error {
	old := t.Root
	up, err := t.insertAt(old, row, log)
	if err != nil {
		return err
	}
	t.Count++
	if up != nil {
		root := t.alloc(false)
		root.Keys = []int64{up.key}
		root.Children = []int{old, up.right}
		t.Root = root.ID
		log.change("新建根页", fmt.Sprintf("P%d 成为新根，分隔键 %d 将左右子树分开。", root.ID, up.key), t, root)
	}
	return nil
}

// 分裂信息逐层返回；父页也可能溢出，直到新根出现或某层吸收了分隔键。
func (t *table) insertAt(id int, row []any, log *result) (*split, error) {
	p := t.Pages[id]
	key := row[0].(int64)
	if p.Leaf {
		i, exists := slices.BinarySearch(p.Keys, key)
		if exists {
			return nil, fmt.Errorf("主键 %d 已存在，整条语句未写入", key)
		}
		log.visit(p, 0, fmt.Sprintf("主键 %d 应放入 P%d 的第 %d 个位置。", key, id, i+1))
		p.Keys = slices.Insert(p.Keys, i, key)
		p.Rows = slices.Insert(p.Rows, i, row)
		if len(p.Keys) <= maxKeys {
			log.change("插入记录", fmt.Sprintf("主键 %d 和整行数据写入内存页 P%d。", key, id), t, p)
			return nil, nil
		}
		// 叶页分裂时保留右页首键，向父页复制一份。
		right := t.alloc(true)
		mid := len(p.Keys) / 2
		right.Keys, right.Rows, right.Next = p.Keys[mid:], p.Rows[mid:], p.Next
		p.Keys, p.Rows, p.Next = p.Keys[:mid:mid], p.Rows[:mid:mid], right.ID
		log.change("叶页分裂", fmt.Sprintf("插入 %d 后超过 3 键，拆成 P%d → P%d。右页首键 %d 将复制到父页。", key, id, right.ID, right.Keys[0]), t, p, right)
		return &split{right.Keys[0], right.ID}, nil
	}

	i := p.branch(key)
	child := p.Children[i]
	log.visit(p, child, routeDetail(p, key, i))
	up, err := t.insertAt(child, row, log)
	if err != nil || up == nil {
		return nil, err
	}
	p.Keys = slices.Insert(p.Keys, i, up.key)
	p.Children = slices.Insert(p.Children, i+1, up.right)
	if len(p.Keys) <= maxKeys {
		log.change("更新父页", fmt.Sprintf("P%d 接入新子页 P%d，新增分隔键 %d。", id, up.right, up.key), t, p)
		return nil, nil
	}
	// 内部分裂与叶页不同：中间键移交父页，不留在左右两个内部页里。
	mid := len(p.Keys) / 2
	pivot := p.Keys[mid]
	right := t.alloc(false)
	right.Keys, right.Children = p.Keys[mid+1:], p.Children[mid+1:]
	p.Keys, p.Children = p.Keys[:mid:mid], p.Children[:mid+1:mid+1]
	log.change("内部页分裂", fmt.Sprintf("P%d 溢出，分出 P%d，提升中间键 %d。", id, right.ID, pivot), t, p, right)
	return &split{pivot, right.ID}, nil
}

func routeDetail(p *page, key int64, i int) string {
	if i == len(p.Keys) {
		return fmt.Sprintf("%d ≥ 最大分隔键 %d，进入最右子页 P%d。", key, p.Keys[i-1], p.Children[i])
	}
	return fmt.Sprintf("第一个大于 %d 的分隔键是 %d，进入它左侧的 P%d。", key, p.Keys[i], p.Children[i])
}
