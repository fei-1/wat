# LeafLab · A visual database lab

[中文](README.md) · **English** · [Download](https://github.com/fei-1/wat/releases/latest) · [Lab manual (Chinese)](docs/labs.md)

[![LeafLab CI](https://github.com/fei-1/wat/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/fei-1/wat/actions/workflows/ci.yml)

Why does a query read three pages the first time and zero the next? LeafLab is a small database built from scratch with the Go standard library. Run SQL, follow the B+ tree, inspect page bytes and watch the LRU cache change. The browser replays recorded execution steps, so scrubbing the timeline never repeats a write.

![Inserting 80 splits leaf P4, copies separator 70 to the root and makes room for 90](docs/split.gif)

The **观察分裂** (Watch a split) preset inserts two rows. With just three keys per page, the first insert splits a leaf. [See the full interface](docs/preview.png). The interface is in Simplified Chinese.

## Quick start

Download the archive for your OS and CPU, extract it to a writable folder and run the command in that folder. The executable includes the UI. You do not need Go or Node.js to run it.

| Platform | Apple silicon / ARM64 | Intel / AMD x64 | Command |
| --- | --- | --- | --- |
| macOS | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-darwin-arm64.tar.gz) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-darwin-amd64.tar.gz) | `./db-lab` |
| Windows | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-windows-arm64.zip) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-windows-amd64.zip) | `.\db-lab.exe` |
| Linux | [arm64](https://github.com/fei-1/wat/releases/latest/download/leaflab-linux-arm64.tar.gz) | [amd64](https://github.com/fei-1/wat/releases/latest/download/leaflab-linux-amd64.tar.gz) | `./db-lab` |

Open <http://127.0.0.1:8787>. Stop with `Ctrl+C`. Check your download against [SHA256SUMS](https://github.com/fei-1/wat/releases/latest/download/SHA256SUMS). The builds are not developer-signed or notarized. To run from source with Go 1.22+:

```sh
git clone https://github.com/fei-1/wat.git
cd wat
go run .
```

On first launch LeafLab creates a seven-row `users` table in `data/` under the working directory. Add `-data ./data/lesson-2 -port 8788` for a fresh lab. Never run two writers against one data directory.

## Try it: a cold read, a cache hit and an eviction

Set **容量** (capacity) to **3** and click **清空缓存** (clear cache). Run the first query twice and the second once. Submit one statement at a time with `⌘/Ctrl + Enter`. **重播** only replays an earlier run.

```sql
SELECT * FROM users WHERE id = 50;
SELECT * FROM users WHERE id = 10;
```

| On the initial table | File reads | Hits | Most → least recently used |
| --- | ---: | ---: | --- |
| First lookup of 50 | 3 | 0 | P4, P3, P0 |
| Second lookup of 50 | 0 | 3 | P4, P3, P0 |
| Lookup of 10 | 1 | 2 | P1, P3, P0 |

Both paths use the header P0 and the root P3. Touching them again makes P4 the eviction candidate when P1 is needed. The counters measure 1 KiB file reads by the engine, not physical disk operations.

<details>
<summary>Range scan: why is P1 a placeholder?</summary>

`id >= 40` starts in P2 and follows the leaf chain to P4. The root provides P1's page number. Rendering the tree does not fetch it.

![SQL editor, page cache, tree traversal and four returned rows](docs/preview.png)

</details>

## From SQL to disk

```mermaid
flowchart TD
    UI["Browser · SQL editor"] -->|POST /api/sql| Parser["Lexer and parser"]
    Parser --> Plan["Plan · point / range / full scan"]
    Plan --> Tree["B+ tree · separators and leaf chain"]
    Tree -->|Fetch| Pool["LRU buffer pool"]
    Pool -->|Miss| File[("Table file .leaf")]
    Tree -->|Writes| Copy["Validate table and edit private copy"]
    Copy -->|Commit| Save["Sync temporary file and replace table"]
    Save --> File
    Save -->|Refresh after success| Pool
    Tree -.-> Replay["Trace and snapshots"]
    Pool -.-> Replay
    Copy -.->|Preview only| Replay
    Replay -.-> UI
```

`CREATE TABLE` and `INSERT` write immediately. For matching `UPDATE` and `DELETE` statements, **预演修改** previews changes. Confirming rechecks the SQL and table snapshot. **放弃预演** discards the preview. A commit replaces the whole table, so one dirty page can mean five pages written.

For local learning only. Each table supports up to 256 rows and six columns, with an `INT` primary key first. Other columns can use `INT` or `TEXT`. `WHERE` accepts a single comparison. No joins, multi-statement transactions or crash recovery. Do not store important data here.

## Roadmap

- [x] SQL parser and plans, B+ tree, binary pages and trace replay
- [x] Write previews, redistribution, merges and root contraction
- [x] On-demand reads, LRU, dirty pages and cold vs. warm queries
- [ ] Write-ahead logging, checkpoints and crash recovery
- [ ] Transactions and rollback
- [ ] MVCC and concurrency control

## Development

```sh
go vet -tags browser ./...
go test -race -cover ./...
go test -run '^$' -bench 'Benchmark(EngineQuery|BufferPoint)' -benchmem
```

With Chrome, Node.js and npm installed, run the isolated browser test:

```sh
npm exec --yes --package=playwright@1.66.1 -- go test -tags browser -run '^TestBrowser$' -count=1 -v
```

[CI](.github/workflows/ci.yml) tests three operating systems before building all six archives. Run `bash scripts/package.sh` on macOS or Linux to build them in `dist/` with Go, Bash, tar, zip, unzip and shasum.
