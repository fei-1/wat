package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type database struct {
	dir  string
	mu   sync.Mutex
	pool bufferPool
}

type step struct {
	Stage   string       `json:"stage"`
	Title   string       `json:"title"`
	Detail  string       `json:"detail"`
	Page    int          `json:"page,omitempty"`
	Target  int          `json:"target,omitempty"`
	Root    int          `json:"root,omitempty"`
	Changes []page       `json:"changes,omitempty"`
	Removed int          `json:"removed,omitempty"`
	Packed  bool         `json:"packed,omitempty"`
	Buffer  *bufferEvent `json:"buffer,omitempty"`
}

type result struct {
	Tokens  []Token   `json:"tokens"`
	AST     Statement `json:"ast"`
	Plan    string    `json:"plan"`
	Columns []Column  `json:"columns"`
	Fields  []string  `json:"fields"`
	Rows    [][]any   `json:"rows"`
	Before  [][]any   `json:"before,omitempty"`
	Preview string    `json:"preview,omitempty"`
	Initial []page    `json:"initial"`
	Root    int       `json:"root"`
	Steps   []step    `json:"steps"`
	Read    int       `json:"read"`
	Written int       `json:"written"`
	Scanned int       `json:"scanned"`
	Count   int       `json:"count"`

	Start     []pageKey `json:"start"`
	Limit     int       `json:"limit"`
	Total     int       `json:"total"`
	Hits      int       `json:"hits"`
	Evictions int       `json:"evictions"`
	Dirty     int       `json:"dirty"`
}

func (r *result) add(stage, title, detail string) {
	r.Steps = append(r.Steps, step{Stage: stage, Title: title, Detail: detail})
}

func (r *result) visit(p *page, target int, detail string) {
	title := "比较分隔键"
	if p.Leaf {
		title = "访问叶页"
	}
	r.Steps = append(r.Steps, step{Stage: "tree", Title: title, Detail: detail, Page: p.ID, Target: target})
}

func (r *result) change(title, detail string, t *table, pages ...*page) *step {
	s := step{Stage: "tree", Title: title, Detail: detail, Root: t.Root, Page: pages[0].ID}
	for _, p := range pages {
		s.Changes = append(s.Changes, p.snapshot())
	}
	r.Steps = append(r.Steps, s)
	return &r.Steps[len(r.Steps)-1]
}

func (db *database) path(name string) string {
	return filepath.Join(db.dir, name+".leaf")
}

func (db *database) execute(sql string) (*result, error) {
	return db.runSQL(sql, false, "")
}

// 网页先预演 UPDATE / DELETE。确认时在同一把写锁下重新核对 SQL 和表快照。
func (db *database) runSQL(sql string, preview bool, expected string) (out *result, err error) {
	tokens, ast, err := parseSQL(sql)
	if err != nil {
		return nil, err
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	defer func() {
		if errors.Is(err, errFormat) {
			db.pool.invalidate(ast.Table, nil)
		}
	}()
	if len(ast.Fields) > 16 {
		return nil, errors.New("最多同时查询 16 列")
	}
	mutation := ast.Kind == "UPDATE" || ast.Kind == "DELETE"
	if expected != "" && !mutation {
		return nil, errors.New("待确认的语句已改变，请重新预演")
	}
	if db.pool.capacity == 0 {
		db.pool.reset(defaultCapacity)
	}
	r := &result{Tokens: tokens, AST: ast, Rows: [][]any{}, Initial: []page{}, Limit: db.pool.capacity}
	r.add("lex", "词法分析", fmt.Sprintf("识别出 %d 个词元，保留字面量的原始写法。", len(tokens)))
	r.add("parse", "构建语法树", fmt.Sprintf("语句类型 %s，目标表 %s。", ast.Kind, ast.Table))
	path := db.path(ast.Table)
	t := &table{}
	if ast.Kind == "CREATE" {
		if _, err := os.Lstat(path); err == nil {
			return nil, fmt.Errorf("表 %s 已存在", ast.Table)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		t.Columns = ast.Columns
		t.Pages = []*page{nil}
		db.pool.invalidate(ast.Table, nil)
		r.Start = db.pool.keys()
		r.Plan = "创建表与主键索引"
		r.add("plan", r.Plan, "首列是整数主键，初始根页同时是一个空叶页。")
		root := t.alloc(true)
		t.Root = root.ID
		r.change("分配根页", "P0 存储表头，P1 保存第一批记录。", t, root)
	} else {
		if err := t.open(path, &db.pool, r); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				db.pool.invalidate(ast.Table, nil)
				return nil, fmt.Errorf("找不到表 %s，请先执行 CREATE TABLE", ast.Table)
			}
			return nil, err
		}
		r.Total, r.Root = len(t.Pages), t.Root
		if ast.Kind == "SELECT" {
			defer t.source.file.Close()
		} else {
			r.add("read", "建立写入副本", "通过缓冲池读取并校验全表。修改只在本次语句的副本中进行。")
			// 写语句已取齐原始页，替换文件前需释放 Windows 上的读句柄。
			readErr := t.materialize()
			if err := errors.Join(readErr, t.source.file.Close()); err != nil {
				return nil, err
			}
		}
		if ast.Kind == "INSERT" {
			if t.Count+len(ast.Values) > maxRows {
				return nil, fmt.Errorf("教学版每张表最多 %d 条记录", maxRows)
			}
			r.Plan = "主键顺序插入"
			r.add("plan", r.Plan, "按 VALUES 的顺序逐行定位叶页，检查主键唯一性。整批成功才会写回。")
			r.Fields = columnNames(t.Columns)
			for i, row := range ast.Values {
				if err := t.checkRow(row); err != nil {
					return nil, fmt.Errorf("第 %d 行：%w", i+1, err)
				}
				if err := t.insert(row, r); err != nil {
					return nil, err
				}
			}
			r.Rows = ast.Values
		} else {
			if mutation && (preview || expected != "") {
				snapshot, err := json.Marshal([]any{sql, t, r.Initial})
				if err != nil {
					return nil, err
				}
				version := fmt.Sprintf("%x", sha256.Sum256(snapshot))
				if expected != "" && version != expected {
					return nil, errors.New("表内容或语句已变化，未写入。请重新预演")
				}
				if preview {
					r.Preview = version
				}
			}
			if err := t.query(r); err != nil {
				return nil, err
			}
			if mutation {
				if err := t.mutate(r); err != nil {
					return nil, err
				}
			}
		}
	}
	r.Columns, r.Count = t.Columns, t.Count
	switch {
	case ast.Kind == "SELECT":
		r.add("result", "返回查询结果", fmt.Sprintf("检查 %d 条记录，返回 %d 行。只读查询没有改写表文件。", r.Scanned, len(r.Rows)))
	case mutation && len(r.Rows) == 0:
		r.Preview = ""
		r.add("result", "没有匹配记录", "没有符合条件的行，未改写表文件。")
	default:
		if err := db.finishWrite(t, path, r); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func columnNames(cols []Column) []string {
	names := make([]string, len(cols))
	for i, col := range cols {
		names[i] = col.Name
	}
	return names
}

func checkType(c Column, v any) error {
	_, numeric := v.(int64)
	if numeric != (c.Type == "INT") {
		return fmt.Errorf("列 %s 需要 %s 类型", c.Name, c.Type)
	}
	return nil
}

func (t *table) checkRow(row []any) error {
	if len(row) != len(t.Columns) {
		return fmt.Errorf("需要 %d 列，实际有 %d 列", len(t.Columns), len(row))
	}
	for i, value := range row {
		if err := checkType(t.Columns[i], value); err != nil {
			return err
		}
	}
	if len(encodeRow(row)) > maxRow {
		return fmt.Errorf("编码后每行最多 %d 字节", maxRow)
	}
	return nil
}

func matches(a any, where *Predicate) bool {
	var order int
	if x, ok := a.(int64); ok {
		order = cmp.Compare(x, where.Value.(int64))
	} else {
		order = strings.Compare(a.(string), where.Value.(string))
	}
	switch where.Op {
	case "=":
		return order == 0
	case "!=":
		return order != 0
	case ">":
		return order > 0
	case ">=":
		return order >= 0
	case "<":
		return order < 0
	default:
		return order <= 0
	}
}

func (t *table) query(r *result) error {
	names := columnNames(t.Columns)
	r.Fields = r.AST.Fields
	if r.AST.Kind != "SELECT" || r.Fields[0] == "*" {
		r.Fields = names
	}
	var projection []int
	for _, field := range r.Fields {
		idx := slices.Index(names, field)
		if idx < 0 {
			return fmt.Errorf("没有列 %s", field)
		}
		projection = append(projection, idx)
	}
	where, col := r.AST.Where, -1
	if where != nil {
		col = slices.Index(names, where.Field)
		if col < 0 {
			return fmt.Errorf("没有列 %s", where.Field)
		}
		if err := checkType(t.Columns[col], where.Value); err != nil {
			return err
		}
	}
	var key int64
	r.Plan = "全表扫描"
	reason := "从最左叶页开始，沿叶链逐行检查。"
	seek, upper := false, false
	if col == 0 && where.Op != "!=" {
		key = where.Value.(int64)
		upper = where.Op == "<" || where.Op == "<="
		seek = !upper
		switch {
		case where.Op == "=":
			r.Plan, reason = "主键点查", "沿分隔键定位一张叶页，在页内二分查找目标键。"
		case upper:
			r.Plan, reason = "主键范围扫描", "从最左侧开始，遇到超出上界的键立即停止。"
		default:
			r.Plan, reason = "主键范围扫描", "先定位下界，再沿叶链向右扫描，无需回到父页。"
		}
	}
	r.add("plan", r.Plan, reason)
	p, err := t.fetch(t.Root)
	if err != nil {
		return err
	}
	// 按需读取时还没有整棵树，逐跳核对主键区间，防止坏指针导致回环或错路。
	low, high := int64(-1<<31), int64(1<<31)
	for !p.Leaf {
		i, detail := 0, "从最左子页开始，按主键升序读取。"
		if seek {
			i = p.branch(key)
			detail = routeDetail(p, key, i)
		}
		r.visit(p, p.Children[i], detail)
		if i > 0 {
			low = p.Keys[i-1]
		}
		if i < len(p.Keys) {
			high = p.Keys[i]
		}
		parent := p
		p, err = t.fetch(parent.Children[i])
		if err != nil {
			return err
		}
		if len(p.Keys) == 0 || p.Keys[0] < low || p.Keys[len(p.Keys)-1] >= high ||
			(!p.Leaf && p.Keys[0] == low) || (p.Leaf && low > -1<<31 && p.Keys[0] != low) {
			return errFormat
		}
		if p.Leaf && ((p.Next == 0) != (high == 1<<31) ||
			(i+1 < len(parent.Children) && p.Next != parent.Children[i+1])) {
			return errFormat
		}
	}
	start := 0
	if seek {
		idx, found := slices.BinarySearch(p.Keys, key)
		start = idx
		if where.Op == ">" && found {
			start++
		}
	}
	for {
		before, stop := len(r.Rows), false
		point := seek && where.Op == "="
		for i := start; i < len(p.Rows); i++ {
			row := p.Rows[i]
			r.Scanned++
			if where == nil || matches(row[col], where) {
				out := make([]any, len(projection))
				for j, index := range projection {
					out[j] = row[index]
				}
				r.Rows = append(r.Rows, out)
			} else if upper {
				stop = true
			}
			if stop || point {
				break
			}
		}
		next := p.Next
		if stop || point {
			next = 0
		}
		detail := fmt.Sprintf("P%d 本页命中 %d 行。", p.ID, len(r.Rows)-before)
		if next > 0 {
			detail += fmt.Sprintf("跟随后继指针，继续访问 P%d。", next)
		} else if stop {
			detail += "已越过范围上界。"
		}
		r.visit(p, next, detail)
		if next == 0 {
			if r.AST.Kind == "SELECT" && t.source != nil && t.source.trace != nil {
				if !seek && !upper {
					if r.Scanned != t.Count {
						return errFormat
					}
					// 全扫描也校验跨层索引；若须补读内部页，必须计入 I/O。
					return t.materialize()
				}
				if len(r.Initial) == len(t.Pages)-1 {
					return t.validate()
				}
			}
			return nil
		}
		prev := p
		p, err = t.fetch(next)
		if err != nil {
			return err
		}
		if !p.Leaf || len(prev.Keys) == 0 || len(p.Keys) == 0 || p.Keys[0] <= prev.Keys[len(prev.Keys)-1] {
			return errFormat
		}
		start = 0
	}
}
