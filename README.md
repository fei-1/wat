# LeafLab · 数据库实验室

**中文** · [English](README.en.md) · [下载程序](https://github.com/fei-1/wat/releases/latest) · [三课实验手册](docs/labs.md)

[![LeafLab CI](https://github.com/fei-1/wat/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/fei-1/wat/actions/workflows/ci.yml)

同一条 SQL，第一次读 3 页，第二次为什么读 0 页？LeafLab 是用 Go 标准库从零写的教学数据库。输入 SQL，就能逐步查看解析结果、B+ 树路径、LRU 缓存和文件字节。回放来自真实执行，拖动进度条不会再执行一次 SQL。

![插入 80 时，叶页 P4 分裂出 P5，分隔键 70 被复制到根页，随后插入 90](docs/split.gif)

上图是「观察分裂」的实际回放。每页最多放 3 个键，插入两条记录就能看到分裂。想看查询路径？[查看完整实验台截图](docs/preview.png)。

## 快速启动

选择与你的系统和处理器匹配的压缩包。解压到可写目录，在该目录打开终端，执行最后一列的命令。网页已内嵌，不需要安装 Go 或 Node.js。

| 系统 | Apple 芯片 / ARM64 | Intel / AMD x64 | 启动 |
| --- | --- | --- | --- |
| macOS | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-darwin-arm64.tar.gz) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-darwin-amd64.tar.gz) | `./db-lab` |
| Windows | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-windows-arm64.zip) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-windows-amd64.zip) | `.\db-lab.exe` |
| Linux | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-linux-arm64.tar.gz) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-linux-amd64.tar.gz) | `./db-lab` |

打开 <http://127.0.0.1:8787>，按 `Ctrl+C` 停止。可用 [SHA256SUMS](https://github.com/fei-1/wat/releases/latest/download/SHA256SUMS) 核对下载。发布包未经开发者证书签名或公证，也可以用 Go 1.22+ 从源码启动：

```sh
git clone https://github.com/fei-1/wat.git
cd wat
go run .
```

首次启动会在当前目录的 `data/` 下创建 7 行示例数据。用 `-data ./data/lesson-2 -port 8788` 可换一套数据和端口。请勿让两个进程同时写同一目录。

## 第一个实验：跟踪一条 SQL

将缓冲池容量设为 **3 页**，点「清空缓存」。连续两次执行第一条 SQL，再执行第二条。一次只运行一条，快捷键是 `⌘/Ctrl + Enter`。

```sql
SELECT * FROM users WHERE id = 50;
SELECT * FROM users WHERE id = 10;
```

| 初始示例表 | 文件读页 | 缓存命中 | 最近使用 → 最久未用 |
| --- | ---: | ---: | --- |
| 第一次查 50 | 3 | 0 | P4、P3、P0 |
| 再次查 50 | 0 | 3 | P4、P3、P0 |
| 改查 10 | 1 | 2 | P1、P3、P0 |

第三次查找仍然需要表头 P0 和根页 P3，只有叶页从 P4 换成了 P1。点击「从文件读页」可看到淘汰过程。这里统计的是引擎读取的 1 KiB 文件页，不是硬件磁盘访问次数。

<details>
<summary>查看范围查询截图：为什么左侧 P1 显示「未访问」？</summary>

`id >= 40` 从 P2 开始，沿叶链走到 P4。根页记录了 P1 的页号，画图时无需读取 P1。

![范围查询的 SQL、缓存顺序、B+ 树访问路径与四条结果](docs/preview.png)

</details>

## 从 SQL 到磁盘

```mermaid
flowchart TD
    UI["浏览器 · SQL 编辑器"] -->|POST /api/sql| Parser["词法分析与语法树"]
    Parser --> Plan["执行计划 · 点查 / 范围 / 全表"]
    Plan --> Tree["B+ 树 · 分隔键与叶链"]
    Tree -->|取页| Pool["LRU 缓冲池"]
    Pool -->|未命中| File[("表文件 .leaf")]
    Tree -->|写语句| Copy["校验全表并修改私有副本"]
    Copy -->|提交| Save["同步临时文件并替换原表"]
    Save --> File
    Save -->|成功后刷新| Pool
    Tree -.-> Replay["执行步骤与快照"]
    Pool -.-> Replay
    Copy -.->|预演不落盘| Replay
    Replay -.-> UI
```

`CREATE TABLE` 和 `INSERT` 立即写入。`UPDATE`、`DELETE` 命中记录后先预演，确认时重新检查 SQL 和原表快照。当前写入仍需替换整张表，修改 1 个脏页可能实际写入 5 页。

这是本机教学工具，每表最多 256 行、6 列，首列是 `INT` 主键。支持 `INT`、`TEXT` 和单个 `WHERE` 比较条件，不支持联表、多语句事务或故障恢复。请勿保存重要数据。

## 路线图

- [x] SQL 解析与执行计划、B+ 树索引、二进制页、逐步回放
- [x] 更新与删除预演、借位、合并、根收缩
- [x] 按需读页、LRU、脏页与冷热查询对照
- [ ] WAL、检查点与崩溃恢复
- [ ] 事务和回滚
- [ ] MVCC 与并发控制

[实验手册](docs/labs.md) 收录三课练习、页格式、源码导读和测试命令。[GitHub Actions](.github/workflows/ci.yml) 在三个系统测试，全部通过后构建六个目标。在 macOS 或 Linux 上可用 `bash scripts/package.sh` 复现打包，产物位于 `dist/`。
