const {chromium} = require(require.resolve('playwright', {paths: process.env.PATH.split(require('node:path').delimiter)}));
const assert = require('node:assert/strict');

async function check() {
    const browser = await chromium.launch({channel: 'chrome'});
    try {
        const p = await browser.newPage({locale: 'zh-CN', viewport: {width: 1366, height: 900}});
        p.setDefaultTimeout(3500);
        const errors = [];
        p.on('pageerror', e => { console.error(e); errors.push(e.message); });
        const click = sel => p.locator(sel).click();
        const execute = async () => {
            await click('#run');
            await p.waitForFunction(() => !busy);
            assert.equal(await p.isVisible('#error'), false, await p.textContent('#error'));
            await p.evaluate(() => pause());
        };
        await p.goto(process.argv[2]);
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#rows tbody tr').count(), 4);
        assert.equal(await p.locator('.node.leaf').count(), 3);
        assert.equal(await p.locator('.node.stub:disabled').count(), 1);
        assert.match(await p.innerText('#flow-detail'), /4 \/ 5 页/);
        console.log('初始页', await p.innerText('#metrics'));
        await click('#play');
        await click('#play');
        const pos = await p.inputValue('#position');
        await click('#next');
        assert.equal(Number(await p.inputValue('#position')), Number(pos) + 1);
        await click('#back');
        assert.equal(await p.inputValue('#position'), pos);
        await p.selectOption('#speed', '4');
        const playback = await p.evaluate(() => run.steps.length * 1400 / Number($('speed').value));
        await click('#play');
        await p.waitForFunction(() => !timer && cursor === run.steps.length - 1, null, {timeout: playback + 3500});
        await click('#back');
        assert.equal(await p.textContent('#play'), '播放');
        await click('[data-sample=find]');
        await p.selectOption('#capacity', '3');
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#frames .vacant').count(), 3);
        await execute();
        assert.match(await p.innerText('#metrics'), /检查 1 行/);
        assert.match(await p.innerText('#buffer-stats'), /命中 0 \/ 3\s+文件读 3/);
        assert.equal(await p.locator('.node.stub:disabled').count(), 2);
        await p.evaluate(() => jump(run.steps.length - 1));
        const order = await p.locator('#frames span').allTextContents();
        assert.deepEqual(order, ['users · P4', 'users · P3', 'users · P0']);
        await execute();
        assert.match(await p.innerText('#buffer-stats'), /命中率 100%.*读 3 → 0 页/s);
        await p.locator('#steps button').filter({hasText: '缓存命中'}).first().click();
        assert.equal(await p.innerText('#frames .hit'), 'users · P0');
        await p.fill('#sql', 'SELECT * FROM users WHERE id = 10;');
        await execute();
        await p.locator('#steps button').filter({hasText: '从文件读页'}).click();
        assert.match(await p.innerText('#flow-detail'), /淘汰 users · P4/);
        await click('#clear-buffer');
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#frames .vacant').count(), 3);
        await p.selectOption('#capacity', '5');
        await p.waitForFunction(() => !busy);
        await click('[data-sample=scan]');
        await execute();
        assert.match(await p.innerText('#metrics'), /检查 7 行/);
        assert.match(await p.innerText('#buffer-stats'), /文件读 5/);
        await click('[data-panel=syntax]');
        assert.match(await p.innerText('#syntax'), /"kind": "SELECT"/);
        await click('[data-sample=update]');
        await execute();
        assert.match(await p.innerText('#preview-title'), /将更新 1 \/ 7 行/);
        assert.match(await p.innerText('#rows'), /许知 → 许然/);
        await p.locator('#steps button').filter({hasText: '标记脏页'}).click();
        assert.equal(await p.innerText('#frames .dirty'), 'users · P4');
        assert.match(await p.innerText('#buffer-stats'), /写 0.*预演脏页 1/);
        await click('#commit');
        await p.waitForFunction(() => !busy && !run.preview);
        assert.match(await p.innerText('#metrics'), /更新 1 行/);
        assert.match(await p.innerText('#flow-detail'), /已同步 5 页，其中 1 个脏页/);
        assert.equal(await p.locator('#frames .dirty').count(), 0);
        await click('[data-sample=delete]');
        await execute();
        assert.match(await p.innerText('#preview-title'), /将删除 4 \/ 7 行/);
        assert.match(await p.innerText('#metrics'), /写 0 页/);
        for (const step of ['叶页借位', '叶页合并', '根页收缩', '整理页号']) {
            await p.locator('#steps button').filter({hasText: step}).first().click();
            assert.equal(await p.innerText('#step-title'), step);
        }
        assert.equal(await p.locator('.node').count(), 1);
        await p.evaluate(() => jump(0));
        assert.equal(await p.locator('.node').count(), 4);
        await click('#discard');
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#rows tbody tr').count(), 7);
        assert.match(await p.innerText('#rows'), /许然/);
        for (const stage of ['叶页分裂', '内部页分裂']) {
            await click('[data-sample=split]');
            await execute();
            await p.getByRole('button', {name: new RegExp(stage)}).first().click();
            assert.ok(await p.locator('.node.pending').count() > 0);
            await p.evaluate(() => jump(run.steps.length - 1));
            assert.equal(await p.locator('.node.pending').count(), 0);
            console.log(stage, await p.innerText('#active-table'));
        }
        await click('.node[data-id="1"]');
        assert.match(await p.innerText('#page'), /文件偏移 1024 B/);
        assert.match(await p.innerText('#page'), /4c 02/);
        await p.reload();
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#rows tbody tr').count(), 8);
        assert.ok(await p.locator('.node.stub').count() > 0);
        assert.equal(await p.locator('.node.leaf:not(.stub)').count(), 4);
        for (const width of [1440, 1080, 875, 810, 500, 390, 320]) {
            await p.setViewportSize({width, height: 844});
            const layout = await p.evaluate(() => ({
                width: document.documentElement.scrollWidth,
                tree: [document.getElementById('viewport').clientWidth, document.getElementById('tree').clientWidth],
                clipped: [...document.querySelectorAll('.card,.title,.bar')].filter(e => e.clientWidth + 2 < e.scrollWidth).map(e => e.className)
            }));
            console.log(width, layout);
            assert.equal(layout.width, width);
            assert.deepEqual(layout.clipped, []);
        }
        await p.fill('#sql', 'select * from users; select * from users');
        await click('#run');
        await p.waitForSelector('#error');
        await click('[data-sample=create]');
        await execute();
        await p.fill('#sql', "INSERT INTO books VALUES (1,'第一本')");
        await execute();
        await p.selectOption('#tables', 'users');
        await p.waitForFunction(() => !busy);
        await p.selectOption('#tables', 'books');
        await p.waitForFunction(() => !busy);
        assert.match(await p.innerText('#rows'), /第一本/);
        await p.fill('#sql', 'DELETE FROM books');
        await execute();
        assert.match(await p.innerText('#preview-tip'), /整张表/);
        await p.fill('#sql', 'DELETE FROM books WHERE id = 1');
        assert.equal(await p.isVisible('#commit'), false);
        await execute();
        await click('#commit');
        await p.waitForFunction(() => !busy && !run.preview);
        assert.match(await p.innerText('#rows'), /已删除的原记录/);
        await p.fill('#sql', 'SELECT * FROM books');
        await execute();
        assert.equal(await p.locator('#rows tbody tr').count(), 0);
        assert.match(await p.innerText('#tree'), /∅/);
        await p.fill('#sql', 'DELETE FROM users');
        await execute();
        await p.evaluate(() => {
            for (let i = 0; i < run.steps.length; i++) jump(i);
        });
        assert.equal(await p.locator('.node').count(), 1);
        assert.match(await p.innerText('#tree'), /∅/);
        await click('#discard');
        await p.waitForFunction(() => !busy);
        assert.equal(await p.locator('#rows tbody tr').count(), 11);
        assert.deepEqual(errors, []);
    } finally {
        await browser.close();
    }
}
check().catch(error => { console.error(error); process.exitCode = 1; });
