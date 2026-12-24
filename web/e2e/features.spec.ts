import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';

async function open(page: Page): Promise<void> {
  await page.goto('/');
  await expect(page.locator('.top .name')).toHaveText('Browser test');
  await expect(page.locator('.status .smsg')).toHaveText(/^3 rows ·/);
}

/** Clicks a button shown only while its row is hovered, as a person would. */
async function hoverClick(page: Page, name: string | RegExp): Promise<void> {
  await page.locator('.rrow', { has: page.getByRole('button', { name, includeHidden: true }) }).first().hover();
  await page.getByRole('button', { name }).click();
}

/** Types a query. The final Escape closes the completion popup, so tests of
 * the popup itself pass popup: it may already be open by then. */
async function setQuery(page: Page, text: string, popup = false): Promise<void> {
  await page.locator('.cm-content').click();
  await page.keyboard.press('Control+a');
  await page.keyboard.press('Delete');
  await page.locator('.cm-content').pressSequentially(text, { delay: 5 });
  if (!popup) await page.keyboard.press('Escape');
}

test('runs the starting query and shows the rail', async ({ page }) => {
  await open(page);
  await expect(page.locator('.rail .ritem', { hasText: 'Telemetry' })).toContainText('3');
  await expect(page.locator('.ghead .hname').first()).toHaveText('TimeGenerated');
  await expect(page.locator('.grow')).toHaveCount(3);
  await expect(page.locator('.histogram')).toBeVisible();
  // Datetimes drop the nanosecond padding and dim trailing zeros.
  await expect(page.locator('.grow[data-r="0"] .gcell[data-c="0"]')).toHaveText('2024-01-01 00:00:00.000');
});

test('renders data as text, never as markup', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry | where host == "gamma" | project details');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row ·/);
  await expect(page.locator('.gcell').first()).toContainText('<img src=x');
  expect(await page.evaluate(() => (window as unknown as { injected?: number }).injected)).toBeUndefined();
  await expect(page.locator('.results img')).toHaveCount(0);
});

test('completes names and underlines errors', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry\n| where ho');
  await page.locator('.cm-content').press('o');
  await page.keyboard.press('Backspace');
  await expect(page.locator('.complete .opt').first()).toContainText('host');
  await page.keyboard.press('Enter');
  await expect(page.locator('.cm-content')).toContainText('| where host');
  await page.keyboard.type(' == ');
  await expect(page.locator('.cm-diag')).toHaveCount(1, { timeout: 5000 });
  await expect(page.locator('.status .sdiag')).not.toBeEmpty();
  await page.keyboard.type('"beta"');
  await expect(page.locator('.cm-diag')).toHaveCount(0, { timeout: 5000 });
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row ·/);
});

test('Enter after a complete word starts a new line', async ({ page }) => {
  await open(page);
  await page.locator('.cm-content').click();
  await page.keyboard.press('Control+a');
  await page.keyboard.press('Delete');
  await page.keyboard.type('Telemetry');
  await page.keyboard.press('Enter');
  await page.keyboard.type('| summarize n = count');
  await expect(page.locator('.complete .opt')).not.toHaveCount(0);
  await page.keyboard.press('Enter');
  await page.keyboard.type('x');
  await expect(page.locator('.cm-line')).toHaveText(['Telemetry', '| summarize n = count', 'x']);
});

test('runs the block under the cursor', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry | count\n\nTelemetry | take 1');
  await page.keyboard.press('Control+Home');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.ghead .hname')).toHaveText(['Count']);
  await page.keyboard.press('Control+End');
  await page.keyboard.press('Shift+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row ·/);
});

test('sorts, inspects and refines from a row', async ({ page }) => {
  await open(page);
  await page.locator('.hcell', { hasText: 'score' }).click();
  await expect(page.locator('.grow[data-r="0"]')).toContainText('beta');
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  await expect(page.locator('.inspector')).toBeVisible();
  await page.locator('.node .ikey').getByText('host', { exact: true }).click();
  await page.keyboard.press('-');
  await expect(page.locator('.cm-content')).toContainText('| where host != "beta"');
  await expect(page.locator('.status .smsg')).toHaveText(/^2 rows ·/);
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  await page.locator('.node', { has: page.locator('.ikey').getByText('details', { exact: true }) }).locator('.twisty').click();
  await page.locator('.node .ikey').getByText('action', { exact: true }).click();
  await page.keyboard.press('p');
  await expect(page.locator('.cm-content')).toContainText('| extend details_action = details.action');
  await expect(page.locator('.ghead .hname').last()).toHaveText('details_action');
});

test('palette opens tables and switches the theme', async ({ page }) => {
  await open(page);
  await page.keyboard.press('Control+k');
  await expect(page.locator('.palette')).toBeVisible();
  await page.keyboard.type('theme');
  await page.keyboard.press('Enter');
  await expect(page.locator('html')).toHaveAttribute('data-theme', /dark|light/);
  // Opening a table writes its query without running it.
  await setQuery(page, 'print x = 1');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row/);
  let runs = 0;
  page.on('request', r => { if (new URL(r.url()).pathname === '/api/query') runs++; });
  await page.keyboard.press('Control+k');
  await page.keyboard.type('Telemetry');
  await page.keyboard.press('Enter');
  await expect(page.locator('.cm-content')).toContainText('Telemetry| take 100');
  await page.getByRole('list', { name: 'Tables' }).getByRole('button', { name: /^Events/ }).click();
  await expect(page.locator('.cm-content')).toContainText('Events| take 100');
  await page.waitForTimeout(500);
  expect(runs).toBe(0);
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row/);
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^3 rows/);
  await page.keyboard.press('Control+k');
  await page.keyboard.press('Escape');
  await expect(page.locator('.palette')).toBeHidden();
});

test('histogram drag sets the time range', async ({ page }) => {
  await open(page);
  const box = (await page.locator('.histogram').boundingBox())!;
  await page.mouse.move(box.x + 2, box.y + 10);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width * 0.4, box.y + 10, { steps: 4 });
  await page.mouse.up();
  await expect(page.locator('.toolbar .range')).not.toHaveText('Time range: All time');
  await expect(page.locator('.status .smsg')).toContainText('range');
  await page.locator('.toolbar .range').click();
  await page.keyboard.press('Enter');
  await expect(page.locator('.toolbar .range')).toHaveText('Time range: All time');
});

test('answers tasks and reveals the flag', async ({ page }) => {
  await open(page);
  await expect(page.locator('.top .task')).toContainText('0/2');
  await page.locator('.results .grid').focus();
  await page.keyboard.press('t');
  const answer = page.getByRole('textbox', { name: /Answer to/ });
  await answer.fill('wrong');
  await answer.press('Enter');
  await expect(page.locator('.tstatus')).toContainText('Not correct');
  await expect(page.locator('.tsubmit')).toBeDisabled();
  await expect(page.locator('.tsubmit')).toBeEnabled({ timeout: 5000 });
  await page.getByRole('textbox', { name: /Answer to/ }).fill('ALPHA');
  await page.getByRole('textbox', { name: /Answer to/ }).press('Enter');
  await expect(page.locator('.tsolved')).toContainText('Solved');
  await page.locator('.tsolved button').click();
  await page.getByRole('textbox', { name: /Answer to/ }).fill('alice');
  await page.getByRole('textbox', { name: /Answer to/ }).press('Enter');
  await expect(page.locator('.flag')).toHaveText('flag{v2_browser}');
  await expect(page.locator('.top .task')).toContainText('2/2');
  await expect(page.getByRole('button', { name: 'Copy flag' })).toBeFocused();
  const heights = await page.locator('.flag, .tcopy').evaluateAll(all => all.map(x => x.getBoundingClientRect().height));
  expect(heights).toEqual([34, 34]);
  // In a short window the task scrolls inside the drawer.
  const size = page.viewportSize()!;
  await page.setViewportSize({ width: size.width, height: 400 });
  const spill = await page.locator('.drawer').evaluate(el => Math.max(...[...el.children].map(x => x.getBoundingClientRect().bottom)) - el.getBoundingClientRect().bottom);
  expect(spill).toBeLessThanOrEqual(0);
  await page.setViewportSize(size);
  for (const scheme of ['dark', 'light'] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    const axe = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']).analyze();
    expect(axe.violations.flatMap(v => v.nodes.map(n => `${v.id}: ${n.target.join(' ')}`)), scheme).toEqual([]);
  }
  // The flag stays one click away from the top line.
  await page.keyboard.press('Escape');
  await expect(page.locator('.drawer')).toBeHidden();
  await page.locator('.flagpill').click();
  await expect(page.locator('.flag')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Copy flag' })).toBeFocused();
});

test('the header names the challenge, and Settings the version', async ({ page }) => {
  await open(page);
  await expect(page.locator('.top')).not.toContainText('Striem');
  await expect(page).toHaveTitle('Browser test · Striem');
  await page.getByRole('button', { name: 'Settings' }).click();
  await expect(page.getByRole('menuitem', { name: /^Striem \S+/ })).toBeVisible();
});

test('menus, saved queries and top values work without the palette', async ({ page }) => {
  await open(page);
  // Time range from the toolbar menu.
  await page.locator('.toolbar .range').click();
  await page.getByRole('menuitemradio', { name: /Last hour/ }).click();
  await expect(page.locator('.toolbar .range')).not.toHaveText('Time range: All time');
  await page.locator('.toolbar .range').click();
  await page.getByRole('menuitemradio', { name: /All time/ }).click();
  await expect(page.locator('.toolbar .range')).toHaveText('Time range: All time');
  // Save, then reopen from the Queries tab.
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click();
  await page.getByRole('tab', { name: 'Queries' }).click();
  await expect(page.getByRole('list', { name: 'Saved queries' }).locator('.ritem')).toHaveCount(1);
  await expect(page.getByRole('list', { name: 'Recent queries' }).locator('.ritem').first()).toBeVisible();
  // The highlight spans the row, with the button inside it.
  const row = page.getByRole('list', { name: 'Saved queries' }).locator('.rrow');
  await row.hover();
  expect(await row.evaluate(el => [getComputedStyle(el).backgroundColor !== 'rgba(0, 0, 0, 0)', el.clientWidth === el.closest('.rail')!.clientWidth])).toEqual([true, true]);
  await hoverClick(page, /^Actions for /);
  await page.getByRole('menuitem', { name: 'Delete' }).click();
  await expect(page.getByRole('list', { name: 'Saved queries' })).toHaveCount(0);
  // Top values from a rail field count over the whole table.
  await page.getByRole('tab', { name: 'Schema' }).click();
  await hoverClick(page, 'Top values of host');
  await expect(page.locator('.ghead .hname')).toHaveText(['host', 'count_']);
  await expect(page.locator('.grow')).toHaveCount(3);
  // The inspector hides empty fields until asked.
  await setQuery(page, 'Telemetry | where host == "alpha"');
  await page.keyboard.press('Control+Enter');
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  await expect(page.locator('.node .ikey', { hasText: /^user$/ })).toHaveCount(0);
  await page.locator('.iempty').click();
  await expect(page.locator('.node .ikey', { hasText: /^user$/ })).toHaveCount(1);
  await page.locator('.iempty').click();
});

test('completes keys inside dynamic columns', async ({ page }) => {
  await open(page);
  // Keys that arrive after more typing still open the popup.
  await page.route('**/api/query', async route => {
    if (route.request().postData()?.includes('bag_keys')) await new Promise(r => setTimeout(r, 700));
    await route.continue();
  });
  await setQuery(page, 'Events | where details.ac', true);
  await expect(page.locator('.complete .opt')).toHaveText([/action/]);
  await page.unroute('**/api/query');
  await setQuery(page, 'Telemetry | where details.', true);
  await expect(page.locator('.complete .opt')).toContainText(['action', 'nested']);
  await page.keyboard.type('ne');
  await page.keyboard.press('Tab');
  await page.keyboard.type('.');
  await expect(page.locator('.complete .opt')).toHaveText([/ok/]);
  await page.keyboard.press('Tab');
  await expect(page.locator('.cm-content')).toHaveText('Telemetry | where details.nested.ok');
});

test('expands dynamic fields in the rail', async ({ page }) => {
  await open(page);
  const fields = page.getByRole('list', { name: 'Fields' });
  const details = fields.locator('.rfield', { has: page.getByRole('button', { name: 'dynamic details', exact: true }) });
  await expect(details.getByRole('button', { name: 'dynamic details', exact: true })).toHaveAttribute('aria-expanded', 'false');
  // The arrow key opens it, like a tree; keys come with their value types.
  await details.getByRole('button', { name: 'dynamic details', exact: true }).focus();
  await page.keyboard.press('ArrowRight');
  const keys = page.getByRole('list', { name: 'Keys of details' });
  await expect(keys.locator(':scope > li .rname')).toHaveText(['action', 'nested']);
  await keys.locator('.rexp').last().click();
  const ok = page.getByRole('list', { name: 'Keys of details.nested' }).getByRole('button', { name: 'bool ok', exact: true });
  await expect(ok).toBeVisible();
  const axe = await new AxeBuilder({ page }).include('.rail').withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']).analyze();
  expect(axe.violations.flatMap(v => v.nodes.map(n => `${v.id}: ${n.target.join(' ')}`))).toEqual([]);
  await setQuery(page, 'Events | where ');
  await ok.click();
  await expect(page.locator('.cm-content')).toHaveText('Events | where details.nested.ok');
  // Top values of a key count over the whole table.
  await hoverClick(page, 'Top values of details.action');
  await expect(page.locator('.ghead .hname')).toHaveText(['action', 'count_']);
  await expect(page.locator('.grow')).toHaveCount(3);
});

test('the inspector closes from its button, Escape or the row', async ({ page }) => {
  await open(page);
  const row = page.locator('.grow[data-r="0"] .gcell').first();
  await row.click();
  await expect(page.locator('.inspector')).toBeVisible();
  await page.getByRole('button', { name: 'Close details' }).click();
  await expect(page.locator('.inspector')).toBeHidden();
  await row.click();
  await page.locator('.tree').focus();
  await page.keyboard.press('Escape');
  await expect(page.locator('.inspector')).toBeHidden();
  await row.click();
  await expect(page.locator('.inspector')).toBeVisible();
  await row.click();
  await expect(page.locator('.inspector')).toBeHidden();
  // An empty result says so below its header, not under it.
  await setQuery(page, 'print x = 1 | where x > 1');
  await page.keyboard.press('Control+Enter');
  // The hidden message already reads "No rows."; wait for this result.
  await expect(page.locator('.status .smsg')).toHaveText(/^0 rows/);
  const empty = page.locator('.gempty');
  await expect(empty).toHaveText('No rows.');
  const head = await page.locator('.ghead').boundingBox();
  const text = await empty.boundingBox();
  expect(text!.y).toBeGreaterThanOrEqual(head!.y + head!.height - 1);
});

test('refining edits the query on screen, before its final take', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry | project host, score | take 2\n\nprint x = 1');
  await page.locator('.cm-line').first().click();
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^2 rows/);
  // The cursor moves to another query; the filter still goes to the first.
  await page.locator('.cm-line').last().click();
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  await page.locator('.node .ikey').getByText('host', { exact: true }).click();
  await page.keyboard.press('-');
  await expect(page.locator('.cm-content')).toContainText('| take 2');
  const doc = await page.locator('.cm-content').innerText();
  expect(doc).toMatch(/Telemetry \| project host, score\n\| where host != "[^"]+" \| take 2\W*\n\W*print x = 1$/);
});

test('sorts datetimes with fractions and timespans by value', async ({ page }) => {
  await open(page);
  await setQuery(page, 'datatable(t:datetime, s:timespan)[datetime(2024-01-01T00:00:00.5Z), 2d, datetime(2024-01-01T00:00:00Z), 23h, datetime(2024-01-01T00:00:01Z), -1h]');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^3 rows/);
  await page.locator('.hcell', { hasText: /^t$/ }).click();
  await expect(page.locator('.grow .gcell:first-child')).toHaveText(['2024-01-01 00:00:00.000', '2024-01-01 00:00:00.500', '2024-01-01 00:00:01.000']);
  await page.locator('.hcell', { hasText: /^s$/ }).click();
  await expect(page.locator('.grow .gcell:nth-child(2)')).toHaveText([/-01:00:00/, /^23:00:00/, /^2\.00:00:00/]);
});

test('errors after emoji point at the right word, and clear on a good run', async ({ page }) => {
  await open(page);
  await setQuery(page, 'print s = "😀😀", t = nosuch');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.cm-diag')).toHaveText('nosuch');
  await setQuery(page, 'print a = 1');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row/);
  await expect(page.locator('.cm-diag')).toHaveCount(0);
  await expect(page.locator('.sdiag')).toHaveText('');
});

test('a comment-only block does not run', async ({ page }) => {
  await open(page);
  await setQuery(page, '// just a note');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).not.toHaveText(/failed/i);
  await expect(page.locator('.cm-diag')).toHaveCount(0);
});

test('summarized results hide the histogram', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry | summarize n = count() by bin(TimeGenerated, 1h)');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/row/);
  await expect(page.locator('.histogram')).toBeHidden();
});

test('the run button stops a running query', async ({ page }) => {
  await open(page);
  // Held back, so the query is still running however fast the server is.
  await page.route('**/api/query', () => {});
  await setQuery(page, 'Telemetry | count');
  await page.keyboard.press('Control+Enter');
  const run = page.getByRole('button', { name: /Stop/ });
  await expect(run).toBeVisible();
  await run.click();
  await expect(page.locator('.status .smsg')).toHaveText('Stopped');
  await expect(page.getByRole('button', { name: /Run/ }).first()).toBeVisible();
});

test('the selected field value stays clear of its actions', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await open(page);
  await setQuery(page, 'Telemetry');
  await page.keyboard.press('Control+Enter');
  await page.locator('.grow[data-r="0"] .gcell').first().click();
  const node = page.locator('.node.active');
  const value = (await node.locator('.ival').boundingBox())!;
  const actions = (await node.locator('.iact').boundingBox())!;
  expect(value.x + value.width).toBeLessThanOrEqual(actions.x + 1);
});

test('a field inserted after a word is kept apart from it', async ({ page }) => {
  await open(page);
  await setQuery(page, 'Telemetry\n| take 100');
  await page.locator('.rail').getByText('host', { exact: true }).first().click();
  await expect(page.locator('.cm-content')).toContainText('| take 100 host');
});

/** A share link's fragment for value. */
function fragment(value: unknown): string {
  return '#q=' + Buffer.from(typeof value === 'string' ? value : JSON.stringify(value)).toString('base64url');
}

test('a copied link adds the query without running it', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await open(page);
  await setQuery(page, 'Telemetry | where host != "héß😀" | take 2');
  await page.getByRole('button', { name: 'Copy link' }).click();
  await expect(page.locator('.status .smsg')).toHaveText('Copied.');
  const link = await page.evaluate(() => navigator.clipboard.readText());
  expect(new URL(link).pathname).toBe('/');
  // The teammate's own text stays, and nothing runs until asked.
  await setQuery(page, 'print mine = 1');
  await page.waitForTimeout(400);
  let runs = 0;
  page.on('request', r => { if (new URL(r.url()).pathname === '/api/query') runs++; });
  await page.goto('about:blank');
  await page.goto(link);
  await expect(page.locator('.status .smsg')).toHaveText('Shared query added. Ctrl+Enter runs it.');
  await expect(page.locator('.cm-line')).toHaveText(['print mine = 1', '', 'Telemetry | where host != "héß😀" | take 2']);
  expect(new URL(page.url()).hash).toBe('');
  await page.waitForTimeout(500);
  expect(runs).toBe(0);
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^2 rows/);
});

test('a link carries its time range, also into an open tab', async ({ page }) => {
  await open(page);
  await page.evaluate(hash => { location.hash = hash; }, fragment({ q: 'Telemetry', start: '2024-01-01T00:05:00Z', end: '2024-01-01T00:15:00Z' }));
  await expect(page.locator('.toolbar .range')).toContainText('2024-01-01 00:05');
  await expect(page.locator('.cm-line').last()).toHaveText('Telemetry');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row ·/);
});

test('malformed links are ignored', async ({ page }) => {
  const bad = ['#q=%%%', '#q=', fragment('not json'), fragment('null'), fragment({ q: 5 }), fragment({ q: ' ' }),
    fragment({ q: 'print 1', start: 'x', end: 'y' }), fragment({ q: 'x'.repeat(40000) }), '#q=_w'];
  for (const hash of bad) {
    await page.goto('about:blank');
    await page.goto('/' + hash);
    await expect(page.locator('.status .smsg'), hash.slice(0, 40)).toHaveText(/^3 rows ·/);
    await expect(page.locator('.cm-content')).toHaveText('Events| take 100');
    expect(new URL(page.url()).hash).toBe('');
  }
});

test('an access key leaves the address bar, and a query beside it stays', async ({ page }) => {
  await page.goto('/#key=secret-access-key');
  await expect(page.locator('.status .smsg')).toHaveText(/^3 rows ·/);
  expect(page.url()).not.toContain('secret');
  await page.goto('about:blank');
  await page.goto('/' + fragment({ q: 'print shared = 1' }) + '&key=secret-access-key');
  await expect(page.locator('.cm-line').last()).toHaveText('print shared = 1');
  expect(new URL(page.url()).hash).toBe('');
  expect(await page.evaluate(() => JSON.stringify(localStorage))).not.toContain('secret');
});

test('a session that ends offers to sign in again', async ({ page }) => {
  await open(page);
  await page.route('**/api/query', route => route.fulfill({ status: 401, json: { error: 'access key required' } }));
  await page.keyboard.press('Control+Enter');
  await expect(page.getByRole('heading')).toHaveText('Access key required');
  await page.unroute('**/api/query');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.locator('.status .smsg')).toHaveText(/^3 rows ·/);
});

test('saved queries have names, which can be changed and reused', async ({ page }) => {
  await open(page);
  const names = page.getByRole('list', { name: 'Saved queries' }).locator('.rname');
  const dialog = page.getByRole('dialog');
  const save = async (query: string, name: string) => {
    await setQuery(page, query);
    await page.getByRole('button', { name: 'Save', exact: true }).click();
    await dialog.getByRole('textbox', { name: 'Query name' }).fill(name);
    await page.keyboard.press('Enter');
  };
  await page.getByRole('tab', { name: 'Queries' }).click();
  await save('Events | take 1', '  ');
  await expect(dialog.getByRole('alert')).toHaveText('Give the query a name.');
  await dialog.getByRole('textbox').fill('One event');
  await page.keyboard.press('Enter');
  await expect(dialog).toHaveCount(0);
  await save('Events | take 2', 'Two events');
  await expect(names).toHaveText(['Two events', 'One event']);
  await expect(page.locator('.rquery')).toHaveText(['Events | take 2', 'Events | take 1']);

  // A name in use is replaced only when asked again.
  await save('Events | take 3', 'One event');
  await expect(dialog.getByRole('alert')).toHaveText('Another query is named One event.');
  await dialog.getByRole('button', { name: 'Replace' }).click();
  await expect(names).toHaveText(['One event', 'Two events']);
  await expect(page.getByRole('button', { name: /^One event/ })).toHaveAttribute('title', 'Events | take 3');

  // Renaming never replaces, and Escape leaves things as they were.
  await hoverClick(page, 'Actions for One event');
  await page.getByRole('menuitem', { name: 'Rename…' }).click();
  await dialog.getByRole('textbox').fill('Two events');
  await page.keyboard.press('Enter');
  await expect(dialog.getByRole('alert')).toHaveText('Another query is named Two events.');
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  await hoverClick(page, 'Actions for One event');
  await page.getByRole('menuitem', { name: 'Rename…' }).click();
  await dialog.getByRole('textbox').fill('Three events');
  await page.keyboard.press('Enter');
  await expect(names).toHaveText(['Three events', 'Two events']);

  // Names are kept, and Ctrl+K finds them.
  await page.reload();
  await page.keyboard.press('Control+k');
  await page.keyboard.type('three events');
  await page.keyboard.press('Enter');
  await expect(page.locator('.cm-content')).toContainText('Events | take 3');
});

test('opening tables and queries does not pile them up', async ({ page }) => {
  await open(page);
  const lines = page.locator('.cm-line');
  const table = (name: string) => page.locator('.rail .ritem', { hasText: name }).first().click();
  // One that was only opened gives way to the next.
  await table('Telemetry');
  await expect(lines).toHaveText(['Telemetry', '| take 100']);
  await table('Events');
  await expect(lines).toHaveText(['Events', '| take 100']);
  // It comes back with one undo.
  await page.keyboard.press('Control+z');
  await expect(lines).toHaveText(['Telemetry', '| take 100']);

  // One that was edited stays, and the next goes below it.
  await page.keyboard.press('Control+End');
  await page.keyboard.insertText('0');
  await table('Events');
  await expect(lines).toHaveText(['Telemetry', '| take 1000', '', 'Events', '| take 100']);
  await table('Telemetry');
  await expect(lines).toHaveText(['Telemetry', '| take 1000', '', 'Telemetry', '| take 100']);

  // One the editor has is gone to, not added again, and a query is run.
  await page.keyboard.press('Control+Home');
  await table('Telemetry');
  await expect(lines).toHaveCount(5);
  await expect(page.locator('.spos')).toHaveText('Ln 5, Col 11');
  await setQuery(page, 'Telemetry | count');
  await page.keyboard.press('Control+Enter');
  await expect(page.locator('.status .smsg')).toHaveText(/^1 row ·/);
  await setQuery(page, 'Telemetry | count\n\nprint 1, 2');
  await page.getByRole('tab', { name: 'Queries' }).click();
  await page.getByRole('list', { name: 'Recent queries' }).locator('.ritem').first().click();
  await expect(lines).toHaveCount(3);
  await expect(page.locator('.spos')).toHaveText('Ln 1, Col 18');
  await expect(page.locator('.ghead .hname')).toHaveText(['Count']);
});
