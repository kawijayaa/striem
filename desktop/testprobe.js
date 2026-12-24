// Drives the interface inside the webview and posts what it saw to /probe.
(async () => {
  const report = { origin: location.origin, violations: [], runs: 0 };
  // Opening files reloads the page, and this script with it.
  Object.assign(report, JSON.parse(sessionStorage.getItem('probe') ?? '{}'));
  document.addEventListener('securitypolicyviolation', e => report.violations.push(`${e.violatedDirective} ${e.blockedURI}`));
  const until = async (what, check) => {
    for (let i = 0; i < 150; i++) {
      const v = await check();
      if (v) return v;
      await new Promise(r => setTimeout(r, 100));
    }
    throw new Error(`timed out waiting for ${what}`);
  };
  const post = (path, body, headers = { 'X-Striem-Request': '1' }) =>
    fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json', ...headers }, body });
  const status = () => document.querySelector('.status .smsg')?.textContent ?? '';
  const dialog = () => document.querySelector('dialog.import');
  const press = text => [...dialog().querySelectorAll('button')].find(b => b.textContent === text).click();
  const settings = () => Object.fromEntries([...dialog().querySelectorAll('[name]')].map(x => [x.name, x.value]));
  const drop = async file => {
    await post('/probe/drop', JSON.stringify(file));
    await until(`the dialog for ${file}`, () => dialog()?.textContent.includes(file));
  };
  try {
    if (!report.opened) {
      // The first run drops a file on the first screen; the second starts
      // with one.
      const title = await until('the first screen', () => document.querySelector('.screen h1')?.textContent);
      report.title = title;
      if (!localStorage.getItem('striem.v2.probe-runs')) await drop('signins.ndjson');
      else await until('the dialog', dialog);
      report.settings = settings();
      report.preview = dialog().querySelector('.itable').textContent;
      report.opened = true;
      sessionStorage.setItem('probe', JSON.stringify(report));
      press('Open');
      return;
    }
    await until('the first result', () => /^\d+ rows? ·/.test(status()));
    report.tables = document.querySelector('.rail')?.textContent ?? '';

    // Through the interface: replace the query and press Run's shortcut. The
    // editor may hold the last run's query, so each step has its own result.
    const editor = document.querySelector('.cm-content');
    const run = async (query, result) => {
      editor.focus();
      document.execCommand('selectAll');
      document.execCommand('insertText', false, query);
      await until('the edit', () => editor.textContent === query);
      editor.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 13, ctrlKey: true, bubbles: true, cancelable: true }));
      await until(query, () => result.test(status()));
    };
    await run('Signins | take 7', /^7 rows ·/);
    await run('Signins | where result == "failure" | count', /^1 row ·/);
    report.cell = await until('a cell', () => document.querySelector('.grow[data-r="0"] .gcell')?.textContent);

    // A body near the 32 KiB query limit arrives whole.
    const padding = '/'.repeat(30000);
    const large = await post('/api/query', JSON.stringify({ query: `print n = strlen("${padding}")` }));
    report.large = { status: large.status, body: await large.text() };
    report.unmarked = (await post('/api/query', '{"query":"print 1"}', {})).status;
    const zone = await post('/api/query', JSON.stringify({ query: 'print datetime_utc_to_local(datetime(2026-08-04 08:00:00), "Asia/Tokyo")' }));
    report.zone = { status: zone.status, body: await zone.text() };

    // The policy holds under the custom scheme.
    const script = document.createElement('script');
    script.textContent = 'window.inlineRan = true';
    document.head.append(script);
    report.inlineRan = window.inlineRan === true;
    report.outside = await fetch('https://example.invalid/').then(() => 'allowed', () => 'blocked');
    await document.fonts.ready;
    report.fonts = [...document.fonts].filter(f => f.status === 'loaded').map(f => f.family);

    report.runs = Number(localStorage.getItem('striem.v2.probe-runs') ?? 0) + 1;
    localStorage.setItem('striem.v2.probe-runs', String(report.runs));

    // A bad file is refused by name, and what was open stays.
    await drop('bad.json');
    press('Open');
    report.refused = await until('the refusal', () => dialog().querySelector('.ifail').textContent);
    press('Cancel');
    report.closed = !dialog();
    await run('Signins | take 5', /^5 rows ·/);
    report.buttons = [...document.querySelectorAll('.top button,.toolbar button')].map(b => b.textContent);
  } catch (error) {
    report.error = `${error} (status line: ${status()})`;
  }
  await post('/probe', JSON.stringify(report));
})();
