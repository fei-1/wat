package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
)

func engineSQL(t testing.TB, db *database, sql string) *result {
	t.Helper()
	r, err := db.execute(sql)
	if err != nil {
		t.Fatalf("%s：%v", sql, err)
	}
	return r
}

func seedEngine(t testing.TB) (*database, [][]any) {
	t.Helper()
	db := &database{dir: t.TempDir()}
	engineSQL(t, db, "CREATE TABLE items (id INT PRIMARY KEY, tag TEXT, code INT)")
	// 对照行按主键升序保存，只有写入顺序被打乱。奇数键留作未命中和追加测试。
	rows := make([][]any, 96)
	values := make([]string, len(rows))
	for pos, i := range rand.New(rand.NewSource(42)).Perm(len(rows)) {
		id := int64(2*i - len(rows))
		tag, code := fmt.Sprintf("组%d", i%5), 1000-id
		rows[i] = []any{id, tag, code}
		values[pos] = fmt.Sprintf("(%d,'%s',%d)", id, tag, code)
	}
	for i := 0; i < len(values); i += 16 {
		engineSQL(t, db, "INSERT INTO items VALUES "+strings.Join(values[i:min(i+16, len(values))], ","))
	}
	return db, rows
}

func engineFile(t *testing.T, db *database) []byte {
	t.Helper()
	data, err := os.ReadFile(db.path("items"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestEngineReopenAndQuery(t *testing.T) {
	original, rows := seedEngine(t)
	db := &database{dir: original.dir}
	data := engineFile(t, db)
	if !bytes.HasPrefix(data, []byte(magic)) || len(data) <= 2*pageSize || len(data)%pageSize != 0 {
		t.Fatalf("表头或页对齐异常：文件长 %d 字节", len(data))
	}

	check := func(sql string, fields []string, want [][]any) int {
		t.Helper()
		r := engineSQL(t, db, sql)
		if !slices.Equal(r.Fields, fields) || len(r.Rows) != len(want) {
			t.Fatalf("%s：得到 %v 共 %d 行，期望 %v 共 %d 行", sql, r.Fields, len(r.Rows), fields, len(want))
		}
		for i, row := range want {
			if !slices.Equal(r.Rows[i], row) {
				t.Fatalf("%s 第 %d 行：得到 %v，期望 %v", sql, i+1, r.Rows[i], row)
			}
		}
		return r.Scanned
	}
	fields := []string{"id", "tag", "code"}
	check("SELECT * FROM items", fields, rows)
	for i, row := range rows {
		sql := fmt.Sprintf("SELECT * FROM items WHERE id = %d", row[0])
		if n := check(sql, fields, rows[i:i+1]); n != 1 {
			t.Fatalf("%s：点查检查了 %d 行", sql, n)
		}
	}
	mid := len(rows) / 2 // 主键 0
	for _, tc := range []struct {
		cond string
		want [][]any
	}{
		{"= 1", nil}, {"< 0", rows[:mid]}, {"<= 0", rows[:mid+1]},
		{"> 0", rows[mid+1:]}, {">= 0", rows[mid:]},
	} {
		sql := "SELECT * FROM items WHERE id " + tc.cond
		if n := check(sql, fields, tc.want); n > len(tc.want)+1 {
			t.Fatalf("%s：返回 %d 行却检查了 %d 行", sql, len(tc.want), n)
		}
	}
	var projected [][]any
	for _, row := range rows {
		if row[1] == "组2" {
			projected = append(projected, []any{row[2], row[0]})
		}
	}
	if n := check("SELECT code,id FROM items WHERE tag = '组2'", []string{"code", "id"}, projected); n != len(rows) {
		t.Fatalf("非索引过滤检查了 %d 行，期望 %d 行", n, len(rows))
	}
}

func TestEngineFailedBatch(t *testing.T) {
	db, _ := seedEngine(t)
	before := engineFile(t, db)
	for _, bad := range []string{"(0,'已有主键',2)", "(1,'批内重复',2)", "(3,'类型错误','2')"} {
		sql := "INSERT INTO items VALUES (1,'合法',1)," + bad
		if _, err := db.execute(sql); err == nil {
			t.Fatalf("错误接受了 %s", sql)
		}
		if !bytes.Equal(before, engineFile(t, db)) {
			t.Fatalf("失败批次改写了原文件：%s", sql)
		}
	}
}

func TestEngineRejectsDamagedFile(t *testing.T) {
	db, _ := seedEngine(t)
	data := engineFile(t, db)
	bad := bytes.Clone(data)
	bad[pageSize] = 0 // 破坏第一页的类型，文件仍然页对齐。
	for name, raw := range map[string][]byte{
		"截断一字节": data[:len(data)-1],
		"缺失整页":  data[:len(data)-pageSize],
		"损坏页":   bad,
	} {
		if err := os.WriteFile(db.path("items"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := db.execute("SELECT * FROM items"); !errors.Is(err, errFormat) {
			t.Errorf("%s：期望格式错误，得到 %v", name, err)
		}
	}
}

func TestEngineSnapshots(t *testing.T) {
	db := &database{dir: t.TempDir()}
	engineSQL(t, db, "CREATE TABLE items (id INT)")
	engineSQL(t, db, "INSERT INTO items VALUES (3),(2),(1)")
	before := engineFile(t, db)
	r := engineSQL(t, db, "INSERT INTO items VALUES (0),(-1),(-2),(-3),(-4),(-5),(-6),(-7),(-8)")

	pages := make(map[int][]byte)
	apply := func(changes []page) {
		t.Helper()
		for _, p := range changes {
			raw := p.encode()
			if p.Used != len(raw) || p.Hex != hex.EncodeToString(raw) {
				t.Fatalf("P%d 快照与当时的编码不符", p.ID)
			}
			for i, row := range p.Rows {
				if i >= len(p.Keys) || p.Keys[i] != row[0] {
					t.Fatalf("P%d 快照中的主键与记录不符", p.ID)
				}
			}
			pages[p.ID] = raw
		}
	}
	check := func(file []byte) {
		t.Helper()
		if (len(pages)+1)*pageSize != len(file) {
			t.Fatalf("回放得到 %d 个数据页，文件长 %d 字节", len(pages), len(file))
		}
		for id := 1; id <= len(pages); id++ {
			if len(pages[id]) == 0 || !bytes.HasPrefix(file[id*pageSize:(id+1)*pageSize], pages[id]) {
				t.Fatalf("P%d 回放结果与落盘字节不符", id)
			}
		}
	}
	apply(r.Initial)
	check(before)
	for _, s := range r.Steps {
		apply(s.Changes)
	}
	check(engineFile(t, db))
}

// 只计预加载后的查询、投影和步骤记录，不含 SQL 解析、文件读取、校验和初始快照。
func BenchmarkEngineQuery(b *testing.B) {
	db, rows := seedEngine(b)
	var tbl table
	if err := tbl.load(db.path("items")); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ name, cond string }{
		{"PrimaryKey", "id = 0"},
		{"FullScan", "code = 1000"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			_, ast, err := parseSQL("SELECT * FROM items WHERE " + tc.cond)
			if err != nil {
				b.Fatal(err)
			}
			var r result
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r = result{AST: ast}
				if err := tbl.query(&r); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if len(r.Rows) != 1 || !slices.Equal(r.Rows[0], rows[len(rows)/2]) {
				b.Fatalf("%s 未返回预期的同一行：%v", tc.cond, r.Rows)
			}
			b.ReportMetric(float64(r.Scanned), "scanned/op")
		})
	}
}
