package main

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func checkMutation(t *testing.T, db *database, sql string, affected, remaining [][]any) {
	t.Helper()
	check := func(label string, got, want [][]any) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s：%s %d 行，期望 %d 行", sql, label, len(got), len(want))
		}
		for i, row := range want {
			if !slices.Equal(got[i], row) {
				t.Fatalf("%s：%s第 %d 行为 %v，期望 %v", sql, label, i+1, got[i], row)
			}
		}
	}
	// 写语句不限定返回顺序；重载时由 load 校验树，再按叶链原序逐行核对。
	got := engineSQL(t, db, sql).Rows
	slices.SortFunc(got, func(a, b []any) int { return cmp.Compare(a[0].(int64), b[0].(int64)) })
	check("返回", got, affected)
	check("重载后", engineSQL(t, &database{dir: db.dir}, "SELECT * FROM items").Rows, remaining)
}

func TestRebalanceReplay(t *testing.T) {
	db, _ := seedEngine(t)
	// 更新后再批量删除，覆盖跨层合并、根收缩和页号整理。
	seen := map[string]bool{}
	for _, sql := range []string{
		"UPDATE items SET tag='新值' WHERE id=0",
		"UPDATE items SET id=101 WHERE id=0",
		"DELETE FROM items WHERE id < 0",
		"DELETE FROM items",
	} {
		r := engineSQL(t, db, sql)
		root := r.Root
		pages := make(map[int]page)
		for _, p := range r.Initial {
			pages[p.ID] = p
		}
		for _, s := range r.Steps {
			seen[s.Title] = true
			if s.Root != 0 {
				root = s.Root
			}
			if s.Packed {
				clear(pages)
			}
			delete(pages, s.Removed)
			for _, p := range s.Changes {
				pages[p.ID] = p
			}
			if pages[root].ID != root {
				t.Fatalf("%s 根页丢失", s.Title)
			}
			for _, p := range pages {
				if p.Hex != hex.EncodeToString(p.encode()) {
					t.Fatalf("%s 历史快照被后续写入改变", s.Title)
				}
				for _, id := range p.Children {
					if _, ok := pages[id]; !ok {
						t.Fatalf("%s 仍引用已回收的子页 P%d", s.Title, id)
					}
				}
				if p.Next != 0 && !pages[p.Next].Leaf {
					t.Fatalf("%s 叶链断裂", s.Title)
				}
			}
		}
		file := engineFile(t, db)
		if len(file) != (len(pages)+1)*pageSize {
			t.Fatal("回放与落盘文件页数不一致")
		}
		for id, p := range pages {
			if !bytes.HasPrefix(file[id*pageSize:], p.encode()) {
				t.Fatalf("%s 最后一帧 P%d 与实际文件不一致", sql, id)
			}
		}
	}
	for _, name := range []string{"叶页借位", "内部页借位", "叶页合并", "内部页合并", "根页收缩", "整理页号"} {
		if !seen[name] {
			t.Errorf("没有覆盖%s", name)
		}
	}
}

func TestMutationRandomDelete(t *testing.T) {
	db, rows := seedEngine(t)
	rng := rand.New(rand.NewSource(73))
	for len(rows) > 0 {
		i := rng.Intn(len(rows))
		row := rows[i]
		rows = slices.Delete(rows, i, i+1)
		checkMutation(t, db, fmt.Sprintf("DELETE FROM items WHERE id = %d", row[0]), [][]any{row}, rows)
	}

	// 删空后复用旧键，并验证省略 WHERE 的整表写入。
	engineSQL(t, db, "INSERT INTO items VALUES (2,'乙',20),(0,'甲',10)")
	rows = [][]any{{int64(0), "甲", int64(1)}, {int64(2), "乙", int64(1)}}
	checkMutation(t, db, "UPDATE items SET code = 1", rows, rows)
	checkMutation(t, db, "DELETE FROM items", rows, nil)
}

func TestMutationFilters(t *testing.T) {
	db, rows := seedEngine(t)
	mid := len(rows) / 2 // 主键 0 在更新范围内，但不在删除范围内。
	for _, row := range rows[:mid+1] {
		row[1], row[2] = "范围", int64(7)
	}
	checkMutation(t, db, "UPDATE items SET tag = '范围', code = 7 WHERE id <= 0", rows[:mid+1], rows)
	checkMutation(t, db, "DELETE FROM items WHERE id < 0", rows[:mid], rows[mid:])

	moved := rows[mid]
	moved[0] = int64(101)
	rows = append(rows[mid+1:], moved)
	checkMutation(t, db, "UPDATE items SET id = 101 WHERE id = 0", [][]any{moved}, rows)

	var changed, kept [][]any
	for _, row := range rows {
		if row[1] == "组2" {
			row[1] = "已改"
			changed = append(changed, row)
		} else {
			kept = append(kept, row)
		}
	}
	checkMutation(t, db, "UPDATE items SET tag = '已改' WHERE tag = '组2'", changed, rows)
	checkMutation(t, db, "DELETE FROM items WHERE tag = '已改'", changed, kept)
}

func TestMutationNoWrite(t *testing.T) {
	db := &database{dir: t.TempDir()}
	engineSQL(t, db, "CREATE TABLE items (id INT PRIMARY KEY, tag TEXT)")
	engineSQL(t, db, "INSERT INTO items VALUES (1,'甲'),(2,'乙')")
	before := engineFile(t, db)
	for _, sql := range []string{"UPDATE items SET tag = '改' WHERE id = 3", "DELETE FROM items WHERE tag = '丙'"} {
		r := engineSQL(t, db, sql)
		if r.Written != 0 || len(r.Rows) != 0 || !bytes.Equal(before, engineFile(t, db)) {
			t.Fatalf("%s：未命中时不应返回行或改写文件", sql)
		}
	}
	for _, sql := range []string{
		"UPDATE items SET id = 2 WHERE id = 1",
		"UPDATE items SET id = 3", // 新键未占用，但批内冲突。
		"UPDATE items SET tag = 1",
		"UPDATE items SET tag = '" + strings.Repeat("长", maxRow/3+1) + "'",
		"UPDATE items SET missing = 1",
		"UPDATE items SET tag = '改' WHERE missing = 1",
		"DELETE FROM items WHERE id = '1'",
		"DELETE FROM items WHERE missing = 1",
	} {
		if _, err := db.execute(sql); err == nil {
			t.Errorf("错误接受了 %s", sql)
		}
		if !bytes.Equal(before, engineFile(t, db)) {
			t.Fatalf("失败语句改写了原文件：%s", sql)
		}
	}
}
