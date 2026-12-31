package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestLocalAPI(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := db.routes()
	for _, path := range []string{"/", "/app.js", "/style.css", "/api/tables"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || rec.Body.Len() == 0 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	post := func(sql string, status int) {
		payload, _ := json.Marshal(map[string]string{"sql": sql})
		req := httptest.NewRequest("POST", "/api/sql", strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status || !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("SQL %q: %d %s", sql, rec.Code, rec.Body.String())
		}
	}
	post("INSERT INTO users VALUES (80, '小满', 32)", http.StatusOK)
	post("INSERT INTO users VALUES (80, '重复', 24)", http.StatusBadRequest)
	post("SELECT name FROM users WHERE id = 80", http.StatusOK)
	post("SELECT * FROM missing", http.StatusBadRequest)
	post("SELECT * FROM users; SELECT * FROM users", http.StatusBadRequest)
	reopened, err := openDatabase(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := engineSQL(t, reopened, "SELECT * FROM users")
	if len(all.Rows) != 8 || all.Rows[7][1] != "小满" {
		t.Fatalf("重启后数据不一致：%v", all.Rows)
	}
}

func TestConcurrentInsert(t *testing.T) {
	db := &database{dir: t.TempDir()}
	engineSQL(t, db, "CREATE TABLE scores (id INT)")
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, err := db.execute("INSERT INTO scores VALUES (" + id + ")"); err != nil {
				t.Error(err)
			}
		}(strconv.Itoa(i + 1))
	}
	wg.Wait()
	if got := engineSQL(t, db, "SELECT * FROM scores").Count; got != 5 {
		t.Fatalf("并发插入后应有 5 行，得到 %d 行", got)
	}
}

func TestBufferReset(t *testing.T) {
	db := openBufferDB(t, t.TempDir())
	handler := db.routes()
	checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 0)
	post := func(body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/buffer/reset", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("重置容量 %s：%d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, invalid := range []string{`{}`, `{"capacity":0}`, `{"capacity":17}`, `{"capacity":2.5}`} {
		post(invalid, http.StatusBadRequest)
	}
	checkBufferPoint(t, db, bufferUser50, 25, 0, 3, 0)
	post(`{"capacity":2}`, http.StatusOK)
	checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 1)
	checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 3)
	post(`{"capacity":16}`, http.StatusOK)
	checkBufferPoint(t, db, bufferUser50, 25, 3, 0, 0)
}

func TestPreviewAndConfirm(t *testing.T) {
	db, err := openDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := db.routes()
	post := func(sql, confirm string, status int) result {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"sql": sql, "confirm": confirm})
		req := httptest.NewRequest("POST", "/api/sql", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var got result
		if rec.Code != status || (status == 200 && json.Unmarshal(rec.Body.Bytes(), &got) != nil) {
			t.Fatalf("%s：%d %s", sql, rec.Code, rec.Body.String())
		}
		return got
	}
	const update = "UPDATE users SET age = 26 WHERE id = 50"
	const remove = "DELETE FROM users WHERE age = 26"
	first := post(update, "", 200)
	if first.Preview == "" || first.Written != 0 || first.Before[0][2] != float64(25) || first.Rows[0][2] != float64(26) {
		t.Fatal("预演应返回修改前后的值，不得写盘")
	}
	post(remove, first.Preview, 400)
	if len(post(remove, "", 200).Rows) != 1 {
		t.Fatal("预演或不匹配的确认改动了原表")
	}
	if got := post(update, first.Preview, 200); got.Written == 0 || got.Preview != "" {
		t.Fatal("未正确提交更新")
	}
	deletion := post(remove, "", 200)
	if deletion.Count != 5 || len(deletion.Rows) != 2 || deletion.Preview == "" {
		t.Fatal("删除预演行数错误")
	}
	post("INSERT INTO users VALUES (99, '新增', 26)", "", 200)
	post(remove, deletion.Preview, 400)
	if post("SELECT * FROM users", "", 200).Count != 8 {
		t.Fatal("过期确认不得影响新写入")
	}
	got := post(remove, post(remove, "", 200).Preview, 200)
	if got.Count != 5 || got.Written == 0 || post("SELECT * FROM users", "", 200).Count != 5 {
		t.Fatal("删除未正确持久化")
	}
	if empty := post(remove, "", 200); empty.Preview != "" || empty.Written != 0 {
		t.Fatal("未命中时不应请求确认或写入")
	}
}
