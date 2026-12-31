'use strict';

const $ = id => document.getElementById(id);
const stages = {lex: 'Lexer', parse: 'Parser', buffer: 'Buffer Pool', read: 'File → RAM', plan: 'Plan', tree: 'B+ Tree', write: 'RAM → File', result: 'Result'};
const types = {keyword: '关键字', ident: '标识符', int: '整数', text: '文本', op: '运算符', punct: '符号'};
let run, cursor, frame, timer, selectedPage, activePanel = 'rows';
let busy = false;
let nextUser = 80;
let previousQuery, poolCleared = false;

function el(tag, text, cls) {
    const node = document.createElement(tag);
    if (text != null) node.textContent = text;
    if (cls) node.className = cls;
    return node;
}

function table(fields, rows, before) {
    const result = el('table');
    const head = result.createTHead().insertRow();
    fields.forEach(name => head.append(el('th', name)));
    const body = result.createTBody();
    for (const [i, record] of rows.entries()) {
        const tr = body.insertRow();
        record.forEach((value, j) => {
            const td = tr.insertCell();
            if (before && before[i][j] !== value) {
                td.append(el('del', before[i][j] === '' ? "''" : before[i][j]), ' → ', el('ins', value === '' ? "''" : value));
            } else {
                td.textContent = value;
            }
        });
    }
    return result;
}

function tokens() {
    const parts = el('div', null, 'tokens');
    for (const token of run.tokens) {
        const item = el('code', token.text, token.kind);
        item.title = types[token.kind];
        parts.append(item);
    }
    return parts;
}

function panel(key) {
    activePanel = key;
    for (const button of $('tabs').children) {
        const show = key === button.dataset.panel;
        button.setAttribute('aria-pressed', show);
        $(button.dataset.panel).hidden = !show;
    }
    if (key === 'page') renderPage();
}

function renderPage() {
    const p = frame.pages.get(selectedPage);
    const box = $('page');
    box.replaceChildren();
    if (!p) {
        box.append(el('p', '这一步还没有分配索引页。', 'empty'));
        return;
    }
    const header = el('div', null, 'bar');
    const selector = el('select');
    selector.setAttribute('aria-label', '查看页号');
    for (const current of frame.pages.values()) {
        selector.add(new Option(`P${current.id} · ${current.leaf ? '叶页' : '内部页'}`, current.id));
    }
    selector.value = p.id;
    selector.onchange = () => selectPage(Number(selector.value));
    header.append(selector, el('span', `文件偏移 ${p.id * 1024} B`), el('span', `已用 ${p.used} / 1024 B`));
    if (p.leaf) header.append(el('span', `后继 ${p.next ? 'P' + p.next : '无'}`));
    box.append(header);
    if (p.leaf && p.rows) box.append(table(run.columns.map(col => col.name), p.rows));
    if (!p.leaf) box.append(el('p', `子页：${p.children.map(id => `P${id}`).join('  ·  ')}　分隔键：${p.keys.join('  ·  ')}`));
    const bytes = p.hex.match(/../g);
    const lines = ['页快照 · 16 进制（前 6 字节为页头，省略末尾补零）'];
    for (let i = 0; i < bytes.length; i += 16) {
        lines.push(`+${i.toString(16).padStart(4, '0')}   ${bytes.slice(i, i + 16).join(' ')}`);
    }
    box.append(el('pre', lines.join('\n')));
}

function selectPage(id) {
    pause();
    selectedPage = id;
    panel('page');
    drawTree();
}

function pageLabel(key) {
    return `${key.table} · P${key.id}`;
}

function bufferSummary(input) {
    poolCleared = false;
    $('buffer').hidden = false;
    $('capacity').value = run.limit;
    const requests = run.read + run.hits;
    const rate = requests ? `${Math.round(run.hits * 100 / requests)}%` : '—';
    const stats = $('buffer-stats');
    stats.replaceChildren(el('strong', `命中率 ${rate}`), `命中 ${run.hits} / ${requests}　文件读 ${run.read}　写 ${run.written}　淘汰 ${run.evictions}　${run.preview ? '预演' : ''}脏页 ${run.dirty}`);
    if (run.ast.kind === 'SELECT' && previousQuery?.sql === input && previousQuery.limit === run.limit) {
        stats.append(el('small', `上次 → 本次：读 ${previousQuery.read} → ${run.read} 页`));
    }
    previousQuery = run.ast.kind === 'SELECT' ? {sql: input, read: run.read, limit: run.limit} : null;
}

function renderFrames(keys, event, message) {
    const slots = [];
    for (let i = 0; i < Number($('capacity').value); i++) {
        const key = keys[i];
        if (!key) {
            slots.push(el('span', '空', 'vacant'));
            continue;
        }
        const dirty = key.table === run.ast.table && event?.dirty?.includes(key.id);
        const label = el('span', pageLabel(key), dirty ? 'dirty' : i === 0 ? event?.op : '');
        label.title = key.id ? `${pageLabel(key)} · 文件偏移 ${key.id * 1024} B` : `${key.table} · 表头`;
        slots.push(label);
    }
    $('frames').replaceChildren(...slots);
    $('flow-detail').textContent = message;
}

function bufferFrame(index) {
    if (poolCleared) return;
    const event = frame.buffer;
    const step = run.steps[index];
    let detail = '回放开始前的缓存 · 从左到右按最近使用排序，P0 为表头。';
    if (event) {
        const subject = `${run.ast.table} · P${event.id}`;
        switch (event.op) {
        case 'hit':
            detail = `内存命中 → ${subject} 移到队首`;
            break;
        case 'miss':
            detail = `文件 → 缓冲池　${subject}　+1 KiB`;
            if (event.evicted) detail += `　淘汰 ${pageLabel(event.evicted)}`;
            break;
        case 'dirty':
            detail = `私有脏页：${event.dirty.map(id => 'P' + id).join('、')} · 共享缓存仍保留已提交版本`;
            break;
        case 'flush':
            detail = `私有副本 → 文件　已同步 ${run.written} 页，其中 ${run.dirty} 个脏页 · 已更新驻留帧`;
            break;
        }
    }
    const done = step.stage === 'result';
    if (done && run.preview) detail = '预演已结束，私有副本未写入，缓存没有未提交的数据。';
    if (done && run.ast.kind === 'SELECT') {
        detail = `本次取了 ${run.hits + run.read} / ${run.total} 页（含表头）。` +
            (run.total > run.initial.length + 1 ? '虚框为未访问的分支。' : '') + '可点左侧步骤查看每次命中与淘汰。';
    }
    renderFrames(event?.frames || run.start, done ? null : event, detail);
}

async function resetBuffer() {
    if (busy) return;
    busy = true;
    pause();
    $('capacity').disabled = $('clear-buffer').disabled = true;
    try {
        const capacity = await request('/api/buffer/reset', {
            method: 'POST', headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({capacity: Number($('capacity').value)})
        });
        poolCleared = true;
        previousQuery = null;
        $('buffer-stats').textContent = `已清空 · 容量 ${capacity} 页`;
        renderFrames([], null, '共享缓存已清空，文件不变。下方保留上次轨迹，请再次执行 SQL 开始冷查。');
    } catch (error) {
        $('capacity').value = run.limit;
        $('flow-detail').textContent = `无法清空缓冲池：${error.message}`;
    } finally {
        busy = false;
        $('capacity').disabled = $('clear-buffer').disabled = false;
    }
}

// 从执行前的不可变快照叠加变化页；拖进度条不发送 SQL。
function at(index) {
    const pages = new Map(run.initial.map(p => [p.id, p]));
    let root = run.root;
    const visits = new Set();
    const edges = new Set();
    let last = root, buffer;
    for (let i = 0; i <= index; i++) {
        const s = run.steps[i];
        if (s.buffer) buffer = s.buffer;
        if (s.packed) {
            // 文件紧凑重排后，旧页号和旧高亮不再对应同一节点。
            pages.clear();
            visits.clear();
            edges.clear();
        }
        if (s.removed) {
            pages.delete(s.removed);
            visits.delete(s.removed);
        }
        if (s.root) root = s.root;
        if (s.page) {
            last = s.page;
            visits.add(s.page);
        }
        if (s.target) edges.add(`${s.page}-${s.target}`);
        for (const p of s.changes || []) pages.set(p.id, p);
    }
    return {pages, root, visits, edges, last, buffer};
}

function line(svg, d, active, dashed) {
    const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    path.setAttribute('d', d);
    path.setAttribute('fill', 'none');
    path.setAttribute('stroke', active ? '#e8903e' : dashed ? '#6cae9f' : '#b6c5cf');
    path.setAttribute('stroke-width', active ? 2.5 : 1.5);
    if (dashed) path.setAttribute('stroke-dasharray', '5 3');
    svg.append(path);
}

function drawTree() {
    const tree = $('tree');
    const viewport = $('viewport');
    const {root, visits, edges} = frame;
    const pages = new Map(frame.pages);
    const positions = new Map();
    const nodes = new Map();
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    tree.replaceChildren(svg);
    if (!root) {
        tree.style.cssText = 'width:auto;height:auto';
        tree.append(el('p', '建表时将分配第一个叶页。', 'empty'));
        return;
    }
    // 点查或范围扫描只沿一条索引路径下降，其余叶页按后继指针访问。
    // 缺失的子页只画页号，不为展示整棵树发起第二次查询。
    const partial = run.ast.kind === 'SELECT' && run.total > pages.size + 1;
    let depth = 0;
    for (let p = pages.get(root); !p.leaf;) {
        depth++;
        p = pages.get(p.children.find(id => pages.has(id)));
    }
    if (partial) {
        const branches = run.initial.filter(p => !p.leaf);
        for (const [level, parent] of branches.entries()) {
            for (const id of parent.children) {
                if (!pages.has(id)) pages.set(id, {id, stub: true, leaf: level + 1 === depth});
            }
        }
    }
    const referenced = new Set();
    const incoming = new Set();
    for (const p of pages.values()) {
        if (p.next) incoming.add(p.next);
        for (const child of p.children || []) referenced.add(child);
        const node = el('button', null, 'node');
        const tag = el('span', `P${p.id}${p.id === root ? ' · 根' : ''}`);
        const keys = el('b');
        if (p.stub) {
            keys.textContent = '未访问';
            node.classList.add('stub');
            node.disabled = true;
        } else {
            for (const key of p.keys.length ? p.keys : ['∅']) keys.append(el('em', key));
        }
        node.append(tag, keys);
        node.classList.toggle('leaf', p.leaf);
        node.classList.toggle('visited', visits.has(p.id));
        node.classList.toggle('current', selectedPage === p.id);
        node.onclick = () => selectPage(p.id);
        node.title = p.stub ? '本次未读取该分支' : `查看 P${p.id} 的数据和字节`;
        node.dataset.id = p.id;
        tree.append(node);
        nodes.set(p.id, node);
    }
    const maxWidth = Math.max(...Array.from(nodes.values(), n => n.offsetWidth));
    const spacing = Math.max(maxWidth + 46, 178);
    let leaves = 0;
    function place(id, level) {
        positions.set(id, {x: spacing * (leaves++ + 0.5), y: level * 116 + 25});
    }
    if (partial) {
        function visit(id, level) {
            const p = pages.get(id);
            if (p.stub || p.leaf) place(id, level);
            else p.children.forEach(child => visit(child, level + 1));
        }
        visit(root, 0);
        // 跨过父页边界的范围扫描可沿叶链进入未下钻的子树。
        for (const p of run.initial) {
            if (p.leaf && !positions.has(p.id)) place(p.id, depth);
        }
    } else {
        let leaf = [...pages.values()].find(p => p.leaf && !incoming.has(p.id));
        while (leaf) {
            place(leaf.id, depth);
            leaf = pages.get(leaf.next);
        }
    }
    function layout(id) {
        if (positions.has(id)) return positions.get(id);
        const children = pages.get(id).children.map(layout);
        const pos = {x: (children[0].x + children.at(-1).x) / 2, y: children[0].y - 116};
        positions.set(id, pos);
        return pos;
    }
    const width = spacing * leaves;
    const height = 112 + depth * 116;
    tree.style.width = `${width}px`;
    tree.style.height = `${height}px`;
    svg.setAttribute('width', width);
    svg.setAttribute('height', height);
    for (const [id, p] of pages) {
        const button = nodes.get(id);
        if (!partial && id !== root && !referenced.has(id)) {
            button.classList.add('pending');
            button.firstChild.textContent += ' · 待接入';
        }
        const {x, y} = layout(id);
        button.style.left = `${x - button.offsetWidth / 2}px`;
        button.style.top = `${y}px`;
        for (const child of p.children || []) {
            const to = layout(child);
            line(svg, `M${x} ${y+58} C${x} ${y+95} ${to.x} ${to.y-32} ${to.x} ${to.y}`, edges.has(`${id}-${child}`));
        }
        if (p.next && pages.has(p.next)) {
            const left = x + button.offsetWidth / 2;
            const right = layout(p.next).x - nodes.get(p.next).offsetWidth / 2;
            const mid = y + 40;
            const active = edges.has(`${id}-${p.next}`);
            line(svg, `M${left} ${mid} H${right-4}`, active, true);
            line(svg, `M${right-9} ${mid-4} l5 4 -5 4`, active);
        }
    }
    const focus = positions.get(selectedPage || root);
    viewport.scrollLeft = focus.x - viewport.clientWidth / 2;
    viewport.scrollTop = focus.y - viewport.clientHeight / 2 + 30;
}

function show(index) {
    cursor = index;
    frame = at(index);
    selectedPage = frame.last;
    const s = run.steps[cursor];
    if (s.buffer?.id && frame.pages.has(s.buffer.id)) selectedPage = s.buffer.id;
    bufferFrame(index);
    $('position').value = cursor;
    $('step-count').textContent = `${cursor + 1} / ${run.steps.length}`;
    $('back').disabled = cursor === 0;
    $('next').disabled = cursor === run.steps.length - 1;
    $('step-title').textContent = s.title;
    $('stage').textContent = stages[s.stage];
    $('detail').textContent = s.detail;
    $('more').replaceChildren();
    if (s.stage === 'lex') $('more').append(tokens());
    if (s.stage === 'parse') $('more').append(el('pre', JSON.stringify(run.ast, null, 2)));
    const list = $('steps');
    Array.from(list.children).forEach((item, i) => {
        item.classList.toggle('active', i === index);
        item.classList.toggle('past', i < index);
    });
    const current = list.children[index];
    list.scrollTop = current.offsetTop - list.firstChild.offsetTop - (list.clientHeight - current.offsetHeight) / 2;
    list.scrollLeft = current.offsetLeft - list.firstChild.offsetLeft - (list.clientWidth - current.offsetWidth) / 2;
    drawTree();
    if (activePanel === 'page') renderPage();
    if (!timer || $('next').disabled) pause();
}

function pause() {
    clearTimeout(timer);
    timer = null;
    $('play').textContent = run && cursor === run.steps.length - 1 ? '重播' : '播放';
}

function play() {
    if (cursor === run.steps.length - 1) show(0);
    $('play').textContent = '暂停';
    timer = setTimeout(() => {
        show(cursor + 1);
        if (cursor < run.steps.length - 1) play();
    }, 1400 / Number($('speed').value));
}

function jump(index) {
    pause();
    show(index);
}

function renderPreview() {
    $('preview').hidden = !run.preview;
    if (!run.preview) return;
    const deleting = run.ast.kind === 'DELETE';
    const action = deleting ? '删除' : '更新';
    const total = deleting ? run.count + run.rows.length : run.count;
    const all = total === run.rows.length;
    $('preview-title').textContent = `预演 · 尚未写入　${run.ast.table}：将${action} ${run.rows.length} / ${total} 行`;
    $('preview-tip').textContent = (all ? '注意：本次影响整张表。' : '') +
        (deleting ? '下方列出了待删除的记录。' : '下方可对照修改前后的值。') + '确认写入后不能撤销。';
    $('commit').classList.toggle('caution', deleting || all);
    $('commit').textContent = `确认${action} ${run.rows.length} 行`;
}

function render(result, autoplay, input) {
    run = result;
    bufferSummary(input);
    renderPreview();
    $('work').hidden = false;
    const name = run.ast.table;
    $('active-table').textContent = `${name}.leaf · ${run.preview ? '预计 ' : ''}${run.count} 行`;
    $('schema').replaceChildren(...run.columns.map((col, i) => {
        const item = el('span');
        item.append(el('b', col.name), ` ${col.type}`);
        if (!i) item.append(el('i', ' PK'));
        return item;
    }));
    $('steps').replaceChildren(...run.steps.map((step, i) => {
        const btn = el('button');
        btn.append(el('span', String(i + 1).padStart(2, '0')), step.title);
        if (step.page) btn.append(el('small', 'P' + step.page));
        if (step.buffer?.op === 'miss' || step.buffer?.op === 'hit') btn.append(el('small', 'P' + step.buffer.id));
        btn.onclick = () => jump(i);
        return btn;
    }));
    $('position').max = run.steps.length - 1;
    $('syntax').replaceChildren(tokens(), el('pre', JSON.stringify(run.ast, null, 2)));
    $('rows').replaceChildren();
    if (run.rows.length) {
        const output = table(run.fields, run.rows, run.before);
        if (run.ast.kind === 'DELETE') output.createCaption().textContent = run.preview ? '待删除的原记录' : '已删除的原记录';
        if (run.before) output.createCaption().textContent = run.preview ? '预演：原值 → 新值' : '已更新：原值 → 新值';
        $('rows').append(output);
    } else {
        $('rows').append(el('p', run.ast.kind === 'CREATE' ? `已创建表 ${name}，可以插入记录了。` : '没有符合条件的记录。', 'empty'));
    }
    const metrics = [run.plan, `读 ${run.read} 页`, `写 ${run.written} 页`];
    if (run.ast.kind === 'SELECT') metrics.push(`检查 ${run.scanned} 行`, `返回 ${run.rows.length} 行`);
    if (run.ast.kind === 'INSERT') metrics.push(`插入 ${run.rows.length} 行`);
    if (run.ast.kind === 'UPDATE' || run.ast.kind === 'DELETE') {
        const action = run.ast.kind === 'UPDATE' ? '更新' : '删除';
        metrics.push(`检查 ${run.scanned} 行`, `${run.preview ? '待' : ''}${action} ${run.rows.length} 行`);
    }
    $('metrics').replaceChildren(...metrics.map(x => el('span', x)));
    if (name === 'users' && !run.preview) {
        const last = [...at(run.steps.length - 1).pages.values()].find(p => p.leaf && !p.next);
        if (last) nextUser = (last.keys.at(-1) ?? 0) + 10;
    }
    panel('rows');
    show(autoplay ? 0 : run.steps.length - 1);
    if (autoplay) play();
}

async function request(url, options) {
    const response = await fetch(url, options);
    const body = await response.json();
    if (!response.ok) throw new Error(body);
    return body;
}

function editSQL() {
    if (!$('preview').hidden) {
        pause();
        $('preview').hidden = $('work').hidden = true;
    }
    $('run-label').textContent = /^\s*(UPDATE|DELETE)\b/i.test($('sql').value) ? '预演修改' : '执行 SQL';
}

async function execute(autoplay = true, confirm = '') {
    if (busy) return;
    busy = true;
    pause();
    $('capacity').disabled = $('clear-buffer').disabled = true;
    $('sql').readOnly = true;
    for (const button of document.querySelectorAll('[data-sample]')) button.disabled = true;
    $('preview').hidden = true;
    $('run').disabled = true;
    $('tables').disabled = true;
    $('error').hidden = true;
    $('status').textContent = '运行中';
    const input = $('sql').value;
    try {
        const result = await request('/api/sql', {
            method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({sql: input, confirm})
        });
        $('status').textContent = '本机连接';
        $('status').classList.remove('off');
        render(result, autoplay, input);
        if (!$('tables').options.length || result.ast.kind === 'CREATE') {
            try {
                const options = await request('/api/tables');
                $('tables').replaceChildren(...options.map(name => new Option(name, name)));
            } catch {
                $('error').textContent = 'SQL 已执行，但表列表未能刷新。请刷新页面后再试。';
                $('error').hidden = false;
            }
        }
        $('tables').value = result.ast.table;
    } catch (error) {
        const offline = error instanceof TypeError;
        $('status').textContent = offline ? '连接异常' : '本机连接';
        $('status').classList.toggle('off', offline);
        $('error').textContent = offline ? '无法连接本机数据库，请检查终端中的服务状态。' : error.message;
        $('error').hidden = false;
        $('buffer').hidden = true;
        $('work').hidden = true;
        $('schema').replaceChildren();
    } finally {
        busy = false;
        $('capacity').disabled = $('clear-buffer').disabled = false;
        $('sql').readOnly = false;
        for (const button of document.querySelectorAll('[data-sample]')) button.disabled = false;
        $('run').disabled = $('tables').disabled = false;
    }
}

function sample(kind) {
    const samples = {
        find: 'SELECT * FROM users\nWHERE id = 50;',
        range: 'SELECT id, name, age\nFROM users\nWHERE id >= 40;',
        scan: 'SELECT id, name, age\nFROM users\nWHERE age = 25;',
        update: "UPDATE users\nSET name = '许然', age = 27\nWHERE id = 50;",
        delete: 'DELETE FROM users\nWHERE id <= 40;',
        split: `INSERT INTO users VALUES\n  (${nextUser}, '周星', 24),\n  (${nextUser + 10}, '苏言', 32);`,
        create: 'CREATE TABLE books (\n  id INT PRIMARY KEY, title TEXT\n);'
    };
    pause();
    $('sql').value = samples[kind];
    editSQL();
    $('sql').focus();
}

for (const button of document.querySelectorAll('[data-sample]')) {
    button.onclick = () => sample(button.dataset.sample);
}
for (let n = 1; n <= 16; n++) $('capacity').add(new Option(`${n} 页`, n));
$('capacity').onchange = resetBuffer;
$('clear-buffer').onclick = resetBuffer;
for (const button of $('tabs').children) button.onclick = () => panel(button.dataset.panel);
$('help').onclick = () => {
    pause();
    $('guide').showModal();
};
$('position').oninput = () => jump(Number($('position').value));
$('speed').onchange = () => {
    if (timer) {
        pause();
        play();
    }
};
$('play').onclick = () => timer ? pause() : play();
$('next').onclick = () => jump(cursor + 1);
$('back').onclick = () => jump(cursor - 1);
$('run').onclick = () => execute();
$('sql').oninput = editSQL;
$('commit').onclick = () => execute(false, run.preview);
$('discard').onclick = () => {
    $('sql').value = `SELECT * FROM ${run.ast.table};`;
    editSQL();
    execute(false);
};
$('sql').onkeydown = event => {
    if ((event.metaKey || event.ctrlKey) && event.key === 'Enter') {
        event.preventDefault();
        execute();
    }
};
$('tables').onchange = () => {
    $('sql').value = `SELECT * FROM ${$('tables').value};`;
    editSQL();
    execute(false);
};
execute(false);
