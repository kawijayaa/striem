import { expect, test, type Page } from '@playwright/test';

async function open(page: Page): Promise<void> {
  await page.goto('/');
  await expect(page.locator('.status .smsg')).toHaveText(/^\d+ rows ·/);
}

/** Replaces the editor's text at once, so no completion popup opens. */
async function setQuery(page: Page, text: string): Promise<void> {
  await page.locator('.cm-content').click();
  await page.keyboard.press('Control+a');
  await page.keyboard.press('Delete');
  await page.keyboard.insertText(text);
}

async function run(page: Page, text: string, status: RegExp): Promise<void> {
  await setQuery(page, text);
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(status);
}

async function openRow(page: Page): Promise<void> {
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  await expect(page.locator('.inspector')).toBeVisible();
}

const field = (page: Page, name: string) => page.locator('.node .ikey').getByText(name, { exact: true });

/** Drags across part of a locator's first line. */
async function dragAcross(page: Page, selector: string): Promise<void> {
  // The histogram's arrival moves and redraws the rows.
  await expect(page.locator('.histogram')).toBeVisible();
  await page.waitForTimeout(100);
  const box = (await page.locator(selector).first().boundingBox())!;
  await page.mouse.move(box.x + 20, box.y + 14);
  await page.mouse.down();
  await page.mouse.move(box.x + 90, box.y + 14, { steps: 5 });
  await page.mouse.up();
}

const selection = (page: Page) => page.evaluate(() => getSelection()!.toString());

/** Two unsolved tasks, whatever the shared server's progress is. */
async function mockTasks(page: Page): Promise<{ attempts: number }> {
  const control = { attempts: 0 };
  const question = (id: string) => ({ id, revision: 1, title: `Task ${id}`, prompt: 'Which?', solved: false, attempts: control.attempts });
  await page.route('**/api/questions', route => route.fulfill({
    json: { questions: [question('one'), question('two')], solvedQuestions: 0, totalQuestions: 2, completed: false },
  }));
  return control;
}

test('Enter after a timespan starts a new line', async ({ page }) => {
  await open(page);
  for (const span of ['1d', '5m', '2h']) {
    await setQuery(page, 'print now() - ');
    await page.keyboard.type(span);
    await expect(page.locator('.complete')).toHaveCount(0);
    await page.keyboard.press('Enter');
    await expect(page.locator('.cm-line')).toHaveText([`print now() - ${span}`, '']);
  }
});

test('results stay in view when the window shrinks', async ({ page }) => {
  await open(page);
  await page.locator('.split').focus();
  for (let i = 0; i < 25; i++) await page.keyboard.press('ArrowDown');
  const tall = (await page.locator('.editor').boundingBox())!.height;
  await page.setViewportSize({ width: 1280, height: 560 });
  const height = async () => (await page.locator('.results').boundingBox())!.height;
  await expect.poll(height).toBeGreaterThan(100);
  await page.reload();
  await expect.poll(height).toBeGreaterThan(100);
  const status = (await page.locator('.status').boundingBox())!;
  const results = (await page.locator('.results').boundingBox())!;
  expect(results.y + results.height).toBeLessThanOrEqual(status.y + 1);
  // The chosen height returns with the room for it.
  await page.setViewportSize({ width: 1440, height: 900 });
  await expect.poll(async () => (await page.locator('.editor').boundingBox())!.height).toBe(tall);
});

test('a new time range runs the query as edited', async ({ page }) => {
  await open(page);
  await run(page, 'Telemetry | take 2\n\nprint other = 1', /^1 row ·/);
  await page.keyboard.press('Control+Home');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^2 rows ·/);
  await page.keyboard.press('End');
  await page.keyboard.insertText(' | take 1');
  // The query that ran is meant, even with the cursor in another.
  await page.keyboard.press('Control+End');
  const sent = page.waitForRequest('**/api/query');
  await page.locator('.toolbar .range').click();
  await page.getByRole('menuitemradio', { name: /All time/ }).click();
  expect((await sent).postDataJSON().query).toBe('Telemetry | take 2 | take 1');
});

test('after Stop, a filter goes to the query whose results are shown', async ({ page }) => {
  await open(page);
  await run(page, 'Telemetry | where score > 0', /^3 rows ·/);
  await page.keyboard.press('Control+End');
  await page.keyboard.insertText('\n\nprint slow = 1');
  await page.route('**/api/query', () => {});
  await page.keyboard.press('Control+Enter');
  await page.getByRole('button', { name: /Stop/ }).click();
  await page.unroute('**/api/query');
  await openRow(page);
  await field(page, 'host').click();
  await page.keyboard.press('-');
  await expect(page.locator('.status .smsg')).toHaveText(/^2 rows ·/);
  await expect(page.locator('.cm-line')).toHaveText(['Telemetry | where score > 0', '| where host != "alpha"', '', 'print slow = 1']);
});

test('the answer keeps its focus and caret when the tab returns', async ({ page }) => {
  const tasks = await mockTasks(page);
  await open(page);
  await page.locator('.top .task').click();
  const answer = page.getByRole('textbox', { name: /Answer to/ });
  await answer.pressSequentially('alha');
  await page.keyboard.press('ArrowLeft');
  await page.keyboard.press('ArrowLeft');
  // A teammate's attempt changes the drawer too.
  for (const attempts of [0, 1]) {
    tasks.attempts = attempts;
    const reply = page.waitForResponse('**/api/questions');
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await reply;
    await expect(page.locator('.tmeta')).toHaveText(new RegExp(`^${attempts} attempt`));
    await expect(answer).toBeFocused();
  }
  await page.keyboard.type('p');
  await expect(answer).toHaveValue('alpha');
});

test('the task list keeps its focus', async ({ page }) => {
  await mockTasks(page);
  await open(page);
  await page.locator('.top .task').click();
  await page.locator('.titem').nth(1).focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('.ttitle')).toHaveText('Task two');
  await expect(page.locator('.titem').nth(1)).toBeFocused();
});

test('text can be selected in the results and the details', async ({ page }) => {
  await open(page);
  await dragAcross(page, '.grow[data-r="0"] .gcell');
  expect(await selection(page)).not.toBe('');
  await expect(page.locator('.inspector')).toBeHidden();
  await openRow(page);
  await dragAcross(page, '.node:nth-child(1) .ival');
  expect(await selection(page)).not.toBe('');
});

test('the right button leaves the details alone', async ({ page }) => {
  await open(page);
  const cell = page.locator('.grow[data-r="0"] .gcell').first();
  await cell.click({ button: 'right' });
  await expect(page.locator('.inspector')).toBeHidden();
  await page.keyboard.press('Escape');
  await openRow(page);
  await cell.click({ button: 'right' });
  await expect(page.locator('.inspector')).toBeVisible();
});

test('Escape stops a query from the editor, after closing the popup', async ({ page }) => {
  await open(page);
  await page.route('**/api/query', () => {});
  await setQuery(page, 'Telemetry');
  await page.keyboard.press('Control+Enter');
  await page.keyboard.type(' | wh');
  await expect(page.locator('.complete')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.locator('.complete')).toHaveCount(0);
  await expect(page.locator('.status .smsg')).toHaveText('Running…');
  await page.keyboard.press('Escape');
  await expect(page.locator('.status .smsg')).toHaveText('Stopped');
});

test('the toolbar fits beside the details with a time range set', async ({ page }) => {
  await open(page);
  await page.locator('.toolbar .range').click();
  await page.getByRole('menuitemradio', { name: /Last 7 days/ }).click();
  await expect(page.locator('.status .smsg')).toContainText('range');
  await openRow(page);
  for (const width of [1024, 1280, 1440]) {
    await page.setViewportSize({ width, height: 800 });
    const bar = (await page.locator('.toolbar').boundingBox())!;
    const link = (await page.getByRole('button', { name: 'Copy link' }).boundingBox())!;
    expect(link.x + link.width, String(width)).toBeLessThanOrEqual(bar.x + bar.width);
  }
});

test('an error after an edit marks the right word, or none', async ({ page }) => {
  await open(page);
  // Only the run may mark errors here.
  await page.route('**/api/query/validate', () => {});
  let release = () => {};
  await page.route('**/api/query', async route => {
    await new Promise<void>(r => { release = r; });
    await route.continue();
  });
  await setQuery(page, 'print a = nosuch');
  const runEdited = async (edit: string) => {
    const sent = page.waitForRequest('**/api/query');
    await page.keyboard.press('Control+Enter');
    await sent;
    await page.keyboard.press('Control+Home');
    await page.keyboard.insertText(edit);
    release();
    await expect(page.locator('.status .smsg')).toHaveText('Query failed');
  };
  await runEdited('print first = 1\n\n');
  await expect(page.locator('.cm-diag')).toHaveText('nosuch');
  await setQuery(page, 'print b = nosuch');
  await page.keyboard.press('ArrowLeft');
  const sent = page.waitForRequest('**/api/query');
  await page.keyboard.press('Control+Enter');
  await sent;
  await page.keyboard.insertText('x');
  release();
  await expect(page.locator('.status .smsg')).toHaveText('Query failed');
  await expect(page.locator('.cm-diag')).toHaveCount(0);
});

test('filtering by key in the details keeps the keyboard in the results', async ({ page }) => {
  await open(page);
  await openRow(page);
  await page.keyboard.press('Alt+3');
  await page.keyboard.press('j');
  await page.keyboard.press('=');
  await expect(page.locator('.inspector')).toBeHidden();
  await expect(page.locator('.results .grid')).toBeFocused();
});

test('including an object matches it however its numbers and keys are written', async ({ page }) => {
  await open(page);
  for (const json of ['{"a":1e21}', '{"a":0.0000001}', '{"a":"\u2028"}', '{"10":1,"9":2}', '{"a":9007199254740993}', '[1.0,"é<b>"]']) {
    await run(page, `print d = parse_json('${json}')`, /^1 row ·/);
    await openRow(page);
    await field(page, 'd').click();
    await page.keyboard.press('=');
    await expect(page.locator('.cm-content')).toContainText('| where');
    await expect(page.locator('.inspector')).toBeHidden();
    await expect(page.locator('.status .smsg'), json).toHaveText(/^1 row ·/);
  }
});

test('the completion popup follows the editor as it scrolls', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry\n' + '| where score > 0\n'.repeat(20) + '| where ho');
  await page.keyboard.type('s');
  const popup = page.locator('.complete');
  await expect(popup).toBeVisible();
  const before = (await popup.boundingBox())!.y;
  const scroller = page.locator('.cm-scroller');
  await scroller.evaluate(e => { e.scrollTop -= 10; });
  await expect.poll(async () => (await popup.boundingBox())!.y).not.toBe(before);
  await scroller.evaluate(e => { e.scrollTop = 0; });
  await expect(popup).toHaveCount(0);
});

test('row counts round up to the next unit', async ({ page }) => {
  await page.route('**/api/schema', async route => {
    const response = await route.fetch();
    const schema = await response.json();
    schema.tables[0].rows = 999_999;
    schema.tables[1].rows = 99_960;
    await route.fulfill({ response, json: schema });
  });
  await open(page);
  await expect(page.locator('.rcount')).toHaveText(['1.0M', '100k']);
});

test('one item is highlighted at a time, wherever the mouse is', async ({ page }) => {
  await open(page);
  await page.locator('.toolbar .range').click();
  await page.locator('.mitem').nth(2).hover();
  await expect(page.locator('.mitem:focus')).toHaveText(/Last 6 hours/);
  await page.keyboard.press('Escape');
  await page.keyboard.press('Control+k');
  await page.locator('.popt').nth(3).hover();
  await expect(page.locator('.popt.active')).toHaveText(/Open tasks/);
  await expect(page.locator('#popt-active')).toHaveCount(1);
  await page.keyboard.press('ArrowDown');
  await expect(page.locator('.popt.active')).toHaveText(/Toggle rail/);
});

test('actions over a row have the row\'s colour behind them', async ({ page }) => {
  await open(page);
  await page.locator('.grow .gcell').first().click();
  await page.locator('.node').nth(2).hover();
  const colours = await page.locator('.node').nth(2).evaluate(el => [el, el.querySelector('.iact')!].map(x => getComputedStyle(x).backgroundColor));
  expect(colours[0]).toBe(colours[1]);
});

test('nothing overlaps or is cut off in a narrow window', async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 600 });
  await open(page);
  await page.locator('.grow .gcell').first().click();
  await expect(page.locator('.inspector')).toBeVisible();
  const search = (await page.locator('.search').boundingBox())!;
  const task = (await page.locator('.btn.task').boundingBox())!;
  expect(search.x + search.width).toBeLessThanOrEqual(task.x);
  const main = (await page.locator('.main').boundingBox())!;
  for (const b of await page.locator('.toolbar .btn').all()) {
    const box = (await b.boundingBox())!;
    expect(box.x + box.width).toBeLessThanOrEqual(main.x + main.width);
  }
});

test('symbols do not depend on the fonts of the system', async ({ page }) => {
  await open(page);
  await openRow(page);
  await page.locator('.toolbar .range').click();
  // Letters, punctuation and the arrows and signs that Inter has.
  const missing = await page.evaluate(() => document.body.innerText.match(/[^\u0000-\u024f\u2010-\u2026\u2191\u2193\u2212]/g));
  expect(missing).toBeNull();
  await expect(page.locator('.toolbar .range .i, .tools [aria-haspopup=menu] .i')).toHaveCount(2);
});

test('the controls of a bar have one height and sit on whole pixels', async ({ page }) => {
  await open(page);
  for (const bar of ['.top', '.toolbar']) {
    const boxes = await page.locator(`${bar} button:visible`).evaluateAll(all => all.map(x => x.getBoundingClientRect()).map(b => [b.y, b.height]));
    expect(new Set(boxes.map(String)).size, bar).toBe(1);
    expect(boxes[0][0] % 1, bar).toBe(0);
    expect(boxes[0][1], bar).toBe(34);
  }
});

test('text selected on the current line looks selected', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Events | where host == "alpha"');
  const line = (await page.locator('.cm-line').first().boundingBox())!;
  // The top of the line, above the letters.
  const clip = { x: line.x + 6, y: line.y + 2, width: 60, height: 3 };
  const before = await page.screenshot({ clip });
  await page.mouse.move(line.x + 2, line.y + 12);
  await page.mouse.down();
  await page.mouse.move(line.x + 160, line.y + 12, { steps: 5 });
  await page.mouse.up();
  await expect(page.locator('.cm-selectionBackground')).toHaveCount(1);
  expect((await page.screenshot({ clip })).equals(before)).toBe(false);
});
