package main

import (
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

//go:embed web/*
var assets embed.FS

const demoSchema = "CREATE TABLE users (id INT PRIMARY KEY, name TEXT, age INT)"
const demoRows = `INSERT INTO users VALUES
	(10, '林间', 26), (20, '周可', 31), (30, '徐航', 22),
	(40, '夏天', 28), (50, '许知', 25), (60, '叶青', 34), (70, '方晴', 29)`

func openDatabase(dir string) (*database, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db := &database{dir: dir}
	if _, err := os.Lstat(db.path("users")); errors.Is(err, os.ErrNotExist) {
		if _, err := db.execute(demoSchema); err != nil {
			return nil, err
		}
		if _, err := db.execute(demoRows); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	// 初始化示例表不是用户的第一次查询。
	db.pool.reset(defaultCapacity)
	return db, nil
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("返回数据失败: %v", err)
	}
}

func (db *database) serveSQL(w http.ResponseWriter, req *http.Request) {
	if req.Header.Get("Content-Type") != "application/json" {
		respond(w, http.StatusUnsupportedMediaType, "需要 JSON 格式的 SQL 请求")
		return
	}
	var input struct{ SQL, Confirm string }
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 32768))
	if err != nil || json.Unmarshal(body, &input) != nil {
		respond(w, http.StatusBadRequest, "请求格式错误或超过 32 KiB")
		return
	}
	r, err := db.runSQL(input.SQL, input.Confirm == "", input.Confirm)
	if err != nil {
		var fileError *os.PathError
		if errors.As(err, &fileError) {
			log.Printf("文件操作失败: %v", err)
			respond(w, http.StatusInternalServerError, "无法读写数据文件，请检查终端提示")
			return
		}
		respond(w, http.StatusBadRequest, err.Error())
		return
	}
	respond(w, http.StatusOK, r)
}

func (db *database) routes() http.Handler {
	web, _ := fs.Sub(assets, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(web)))
	mux.HandleFunc("POST /api/sql", db.serveSQL)
	mux.HandleFunc("POST /api/buffer/reset", func(w http.ResponseWriter, req *http.Request) {
		var input struct{ Capacity int }
		raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 256))
		if req.Header.Get("Content-Type") != "application/json" || err != nil ||
			json.Unmarshal(raw, &input) != nil || input.Capacity < 1 || input.Capacity > 16 {
			respond(w, http.StatusBadRequest, "缓冲池容量须为 1 至 16 页")
			return
		}
		db.mu.Lock()
		db.pool.reset(input.Capacity)
		db.mu.Unlock()
		respond(w, http.StatusOK, input.Capacity)
	})
	mux.HandleFunc("GET /api/tables", func(w http.ResponseWriter, req *http.Request) {
		items, err := os.ReadDir(db.dir)
		if err != nil {
			respond(w, 500, "无法读取表目录")
			return
		}
		names := []string{}
		for _, item := range items {
			if item.Type().IsRegular() && strings.HasSuffix(item.Name(), ".leaf") {
				names = append(names, strings.TrimSuffix(item.Name(), ".leaf"))
			}
		}
		respond(w, 200, names)
	})
	return mux
}

func main() {
	dir := flag.String("data", "data", "本地表文件目录")
	port := flag.Int("port", 8787, "仅监听本机的 HTTP 端口")
	flag.Parse()
	db, err := openDatabase(*dir)
	if err != nil {
		log.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	server := &http.Server{Addr: addr, Handler: db.routes(), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("LeafLab  http://%s  ·  数据目录 %s  ·  按 Ctrl+C 停止", addr, db.dir)
	log.Fatal(server.ListenAndServe())
}
