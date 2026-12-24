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
  const dialog = () => document.querySelector('dialog.dialog');
  const press = text => [...dialog().querySelectorAll('button')].find(b => b.textContent === text).click();
  const settings = () => Object.fromEntries([...dialog().querySelectorAll('[name]')].map(x => [x.name, x.value]));
  const drop = async file => {
    await post('/probe/drop', JSON.stringify(file));
    await until(`the dialog for ${file}`, () => dialog()?.textContent.includes(file));
  };
  // Each step that reloads the page saves where to go on.
  const next = step => {
    report.step = step;
    sessionStorage.setItem('probe', JSON.stringify(report));
  };
  const click = (within, text) => [...document.querySelectorAll(within)].find(b => b.textContent.includes(text)).click();
  // What the left rail lists as saved.
  const queries = async () => {
    click('.rail button', 'Queries');
    await new Promise(r => setTimeout(r, 100));
    return document.querySelector('.rail').textContent;
  };
  const files = () => [...document.querySelectorAll('.top .btn')].map(b => b.textContent).join('|');
  const firstScreen = () => until('the first screen', () => document.querySelector('.screen h1')?.textContent);
  try {
    if (!report.step) {
      // The first run drops a file on the first screen; the second starts
      // with one.
      report.title = await firstScreen();
      if (!localStorage.getItem('striem.v2.probe-runs')) await drop('signins.ndjson');
      else await until('the dialog', dialog);
      report.settings = settings();
      report.preview = dialog().querySelector('.itable').textContent;
      next('query');
      return press('Open');
    }
    if (report.step === 'added') {
      await until('the first result', () => /^\d+ rows? ·/.test(status()));
      report.files = files();
      report.kept = document.querySelector('.cm-content').textContent;
      [...document.querySelectorAll('.top .btn')].find(b => b.textContent.startsWith('Files')).click();
      report.leftOut = (await until('the files', () => dialog()?.querySelector('.ifiles') && (dialog().querySelectorAll('.ifile')[1].click(), dialog().querySelector('.ileft')))).textContent;
      next('closed');
      return press('Close workspace');
    }
    if (report.step === 'closed') {
      await firstScreen();
      const recent = await until('the workspaces', () => document.querySelector('.sopen'));
      report.recent = recent.textContent;
      next('reopened');
      return recent.click();
    }
    if (report.step === 'reopened') {
      await until('the first result', () => /^\d+ rows? ·/.test(status()));
      report.reopened = document.querySelector('.rail').textContent;
      // Free the space of one file. It stays in the workspace.
      [...document.querySelectorAll('.top .btn')].find(b => b.textContent.startsWith('Files')).click();
      (await until('the files', () => dialog()?.querySelectorAll('.ifile')[1])).click();
      press('Free up space');
      next('freed');
      return press('Apply');
    }
    if (report.step === 'freed') {
      await until('the first result', () => /^\d+ rows? ·/.test(status()));
      report.freed = document.querySelector('.rail').textContent;
      [...document.querySelectorAll('.top .btn')].find(b => b.textContent.startsWith('Files')).click();
      report.freed += (await until('the files', () => dialog()?.querySelectorAll('.ifile')[1])).textContent;
      press('Cancel');
      // Save a query here, then make another workspace.
      click('.toolbar button', 'Save');
      dialog().querySelector('input').value = 'First five';
      press('Save');
      await until('the query to be saved', () => !dialog());
      report.hunts = [await queries()];
      report.name = document.querySelector('.top .name').textContent;
      document.querySelector('.top .name').click();
      click('.menu .mitem', 'New workspace…');
      dialog().querySelector('input').value = `Case ${report.runs}`;
      next('created');
      return press('Create');
    }
    if (report.step === 'created') {
      report.created = await firstScreen();
      await drop('signins.ndjson');
      next('second');
      return press('Apply');
    }
    if (report.step === 'second') {
      await until('the first result', () => /^\d+ rows? ·/.test(status()));
      report.hunts.push(await queries());
      document.querySelector('.top .name').click();
      next('home');
      return click('.menu .mitem', 'All workspaces');
    }
    if (report.step === 'home') {
      // Free the first workspace's space, and import its files again.
      const row = () => [...document.querySelectorAll('.spaces li')].find(li => li.querySelector('.sname').textContent === report.name);
      (await until('the workspaces', row)).querySelector('.smore').click();
      click('.menu .mitem', 'Free up space');
      report.note = await until('the space', () => /.*freed.*/i.exec(document.querySelector('.spaces p').textContent)?.[0]);
      report.row = row().textContent;
      next('empty');
      return row().querySelector('.sopen').click();
    }
    if (report.step === 'empty') {
      report.empty = await firstScreen();
      click('.screen button', 'Open its files…');
      await until('the dialog', () => dialog()?.querySelectorAll('.ifile').length === 2);
      report.focus = document.activeElement?.name;
      next('again');
      return press('Apply');
    }
    if (report.step === 'again') {
      await until('the first result', () => /^\d+ rows? ·/.test(status()));
      report.again = document.querySelector('.rail').textContent;
      report.hunts.push(await queries());
      await post('/probe', JSON.stringify(report));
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

    await run('Signins', /^60 rows ·/);
    [...document.querySelectorAll('.toolbar button')].find(b => b.textContent === 'Export').click();
    [...document.querySelectorAll('.menu .mitem')].find(b => b.textContent.includes('CSV')).click();
    report.exported = await until('the export', () => /^(?!Exporting|60 rows)/.test(status()) && status());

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
    report.buttons = [...document.querySelectorAll('.top button,.toolbar button')].map(b => b.textContent);
    await run('Signins | take 5', /^5 rows ·/);
    await drop('bad.json');
    press('Apply');
    report.refused = await until('the refusal', () => dialog().querySelector('.ifail')?.textContent);
    next('added');
    return press('Leave out unreadable records');
  } catch (error) {
    report.error = `${error} (status line: ${status()})`;
  }
  await post('/probe', JSON.stringify(report));
})();
