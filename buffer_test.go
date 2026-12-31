package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const bufferUser10 = "SELECT age FROM users WHERE id = 10"
const bufferUser50 = "SELECT age FROM users WHERE id = 50"

func openBufferDB(t *testing.T, dir string) *database {
	t.Helper()
	db, err := openDatabase(dir)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func checkBufferPoint(t *testing.T, db *database, sql string, age int64, read, hits, evictions int) {
	t.Helper()
	r := engineSQL(t, db, sql)
	if len(r.Rows) != 1 || !slices.Equal(r.Rows[0], []any{age}) {
		t.Fatalf("%s：得到 %v，期望年龄 %d", sql, r.Rows, age)
	}
	if r.Read != read || r.Hits != hits || r.Evictions != evictions || r.Written != 0 || r.Dirty != 0 {
		t.Fatalf("%s：读/命中/淘汰 %d/%d/%d，期望 %d/%d/%d；写 %d，脏页 %d",
			sql, r.Read, r.Hits, r.Evictions, read, hits, evictions, r.Written, r.Dirty)
	}
}

func TestBufferPointLRU(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	db.pool.reset(3)
	checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 0)
	checkBufferPoint(t, db, bufferUser50, 25, 0, 3, 0)
	// P0 和根页刚被访问，换叶时应淘汰上次的叶页。
	checkBufferPoint(t, db, bufferUser10, 26, 1, 2, 1)
	checkBufferPoint(t, db, bufferUser50, 25, 1, 2, 1)
}

func TestBufferDeepPoint(t *testing.T) {
	db, rows := seedEngine(t)
	scan := engineSQL(t, &database{dir: db.dir}, "SELECT * FROM items")
	db.pool.reset(16)
	r := engineSQL(t, db, "SELECT * FROM items WHERE id = 0")
	if len(r.Rows) != 1 || !slices.Equal(r.Rows[0], rows[len(rows)/2]) ||
		r.Hits != 0 || r.Read <= 3 || r.Read >= scan.Read {
		t.Fatalf("深树点查得到 %v，读 %d 页、命中 %d 页，全表扫描读 %d 页", r.Rows, r.Read, r.Hits, scan.Read)
	}
}

func TestBufferTableIsolation(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	engineSQL(t, db, "CREATE TABLE items (id INT PRIMARY KEY, age INT)")
	engineSQL(t, db, "INSERT INTO items VALUES (10,99)")
	db = openBufferDB(t, db.dir)
	checkBufferPoint(t, db, bufferUser10, 26, 3, 0, 0)
	checkBufferPoint(t, db, "SELECT age FROM items WHERE id = 10", 99, 2, 0, 0)
	checkBufferPoint(t, db, bufferUser10, 26, 0, 3, 0)
	checkBufferPoint(t, db, bufferUser50, 25, 1, 2, 1)
}

func TestBufferPreviewAndPack(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	ages := []int64{26, 31, 22, 28, 25, 34, 29}
	check := func(d *database) *result {
		t.Helper()
		r := engineSQL(t, d, "SELECT age FROM users")
		match := func(row []any, age int64) bool { return len(row) == 1 && row[0] == age }
		if r.Count != len(ages) || !slices.EqualFunc(r.Rows, ages, match) {
			t.Fatalf("表头 %d 行，查询得到 %v，期望 %v", r.Count, r.Rows, ages)
		}
		return r
	}
	check(db)
	confirm := func(sql string, pages int, want []int64) {
		t.Helper()
		p, err := db.runSQL(sql, true, "")
		if err != nil || p.Preview == "" || p.Written != 0 {
			t.Fatalf("%s：预演失败或写入了文件：%v", sql, err)
		}
		if r := check(db); r.Read != 0 || r.Hits != 5 {
			t.Fatalf("%s 预演后读 %d 页、命中 %d 页", sql, r.Read, r.Hits)
		}
		r, err := db.runSQL(sql, false, p.Preview)
		if err != nil || r.Written == 0 || r.Dirty == 0 {
			t.Fatalf("%s：确认失败或未写回脏页：%v", sql, err)
		}
		ages = want
		check(db)
		if fresh := check(openBufferDB(t, db.dir)); fresh.Read != pages || fresh.Hits != 0 {
			t.Fatalf("%s 重开后读 %d 页、命中 %d 页，期望冷读 %d 页", sql, fresh.Read, fresh.Hits, pages)
		}
	}
	confirm("UPDATE users SET age = 99 WHERE id = 50", 5, []int64{26, 31, 22, 28, 99, 34, 29})
	confirm("DELETE FROM users WHERE id = 10", 4, []int64{31, 22, 28, 99, 34, 29})
}

func TestBufferExternalReplace(t *testing.T) {
	db, other := openBufferDB(t, t.TempDir()), openBufferDB(t, t.TempDir())
	engineSQL(t, other, "UPDATE users SET age = 99 WHERE id = 50")
	engineSQL(t, db, bufferUser50)
	path, src := db.path("users"), other.path("users")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// 保持文件大小和修改时间相同，只替换 inode。
	if err := os.Chtimes(src, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, path); err != nil {
		t.Fatal(err)
	}
	checkBufferPoint(t, db, bufferUser50, 99, 3, 0, 0)
}

type measuredReader struct {
	io.ReaderAt
	offsets []int64
}

func (m *measuredReader) ReadAt(p []byte, off int64) (int, error) {
	m.offsets = append(m.offsets, off)
	return m.ReaderAt.ReadAt(p, off)
}

func TestBufferFileReads(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	file, err := os.Open(db.path("users"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	reader := &measuredReader{ReaderAt: file}
	r := &result{AST: Statement{Table: "users"}}
	db.pool.reset(3)
	for _, id := range []int{0, 3, 4, 0, 3, 4, 0, 3, 1} {
		if _, err := db.pool.read(reader, info, r, id); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(reader.offsets, []int64{0, 3072, 4096, 1024}) ||
		r.Read != len(reader.offsets) || r.Hits != 5 || r.Evictions != 1 {
		t.Fatalf("文件读偏移 %v，读/命中/淘汰 %d/%d/%d", reader.offsets, r.Read, r.Hits, r.Evictions)
	}
	before := db.pool.keys()
	if _, err := db.pool.read(reader, info, r, 5); !errors.Is(err, io.EOF) ||
		!slices.Equal(before, db.pool.keys()) || r.Read != 4 || r.Evictions != 1 {
		t.Fatalf("读取失败不应淘汰有效页或产生成功记录：%v", err)
	}
}

func TestBufferFailedCommit(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	var tbl table
	r := &result{AST: Statement{Table: "users", Kind: "UPDATE"}}
	if err := tbl.open(db.path("users"), &db.pool, r); err != nil {
		t.Fatal(err)
	}
	defer tbl.source.file.Close()
	if err := tbl.materialize(); err != nil {
		t.Fatal(err)
	}
	tbl.Pages[4].Rows[0] = []any{int64(50), "许知", int64(99)}
	// 让临时文件能创建和同步，但无法以文件替换目录，模拟最后一步失败。
	target := filepath.Join(db.dir, "blocked")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := db.finishWrite(&tbl, target, r); err == nil || r.Dirty != 1 || r.Written != 0 {
		t.Fatalf("失败的替换不可发布：%v，脏页 %d，已提交 %d", err, r.Dirty, r.Written)
	}
	if tmp, err := filepath.Glob(filepath.Join(db.dir, ".leaf-*.tmp")); err != nil || len(tmp) != 0 {
		t.Fatalf("临时文件未清理：%v，%v", tmp, err)
	}
	checkBufferPoint(t, db, bufferUser50, 25, 0, 3, 0)
	checkBufferPoint(t, openBufferDB(t, db.dir), bufferUser50, 25, 3, 0, 0)
}

func TestBufferPartialValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
		value  byte
	}{
		{"根指回自身", 3*pageSize + 6, 3},
		{"重复子页", 3*pageSize + 14, 1},
		{"错误分隔键", 3*pageSize + 18, 49},
		{"末叶成环", 4*pageSize + 2, 1},
		{"未访问的左叶损坏", pageSize, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openBufferDB(t, t.TempDir())
			path := db.path("users")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data[tc.offset] = tc.value
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			sql := bufferUser50
			if tc.offset == pageSize {
				// 点查右叶不应为了快照接触左叶。
				checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 0)
				sql = bufferUser10
			}
			for _, query := range []string{sql, "SELECT * FROM users", "DELETE FROM users WHERE id = 50"} {
				if _, err := db.execute(query); !errors.Is(err, errFormat) || len(db.pool.frames) != 0 {
					t.Fatalf("%s 未正确拒绝坏页并清除缓存：%v", query, err)
				}
			}
		})
	}
}

// 同一条 SQL 走完整引擎路径；冷查只重置 LeafLab 的缓存，不清理系统文件缓存。
func BenchmarkBufferPoint(b *testing.B) {
	db, rows := seedEngine(b)
	const sql = "SELECT * FROM items WHERE id = 0"
	for _, mode := range []string{"Cold", "Hot"} {
		b.Run(mode, func(b *testing.B) {
			db.pool.reset(16)
			if mode == "Hot" {
				engineSQL(b, db, sql)
			}
			var reads, hits int
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "Cold" {
					db.pool.reset(16)
				}
				r, err := db.execute(sql)
				if err != nil || len(r.Rows) != 1 || !slices.Equal(r.Rows[0], rows[len(rows)/2]) {
					b.Fatalf("查询未返回预期记录：%v", err)
				}
				reads += r.Read
				hits += r.Hits
			}
			b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
			b.ReportMetric(float64(hits)/float64(b.N), "hits/op")
		})
	}
}
