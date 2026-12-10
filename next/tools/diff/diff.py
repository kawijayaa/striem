"""Differential test: runs each query in a corpus against the v1 reference
server and a v2 server and compares the results.

Usage: python3 -I diff.py CORPUS.kql V1 V2_URL [--only NAME] [--show] [--record FILE]

V1 is the reference server's URL, or a golden file of its responses that
--record wrote, so v1 need not be running.

The corpus holds queries separated by lines of the form `// name: <name>`.
"""
import datetime, json, math, re, sys, urllib.request

ORDERED = re.compile(r'\b(sort|order|top|serialize|row_number|prev|next|row_cumsum|take|limit|top-nested|make_list|make_set|scan)\b', re.I)
DATETIME = re.compile(r'^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z$')


def run(url, query):
    request = urllib.request.Request(url + '/api/query', data=json.dumps({'query': query}).encode(),
                                     headers={'Content-Type': 'application/json', 'X-Striem-Request': '1'})
    try:
        with urllib.request.urlopen(request, timeout=60) as response:
            return json.load(response)
    except urllib.error.HTTPError as error:
        try:
            return json.load(error)
        except Exception:
            return {'error': 'HTTP %d' % error.code}
    except Exception as error:
        return {'error': repr(error)}


def norm_time(text):
    whole, _, frac = text[:-1].partition('.')
    frac = (frac + '0000000')[:7].rstrip('0')
    return 'T' + whole + ('.' + frac if frac else '')


def norm(cell):
    if cell is None or cell == '':
        return None
    if isinstance(cell, bool):
        return cell
    if isinstance(cell, (int, float)):
        if isinstance(cell, float) and cell.is_integer() and abs(cell) < 2**53:
            return int(cell)
        if isinstance(cell, float):
            return float('%.9g' % cell)
        return cell
    if isinstance(cell, str):
        if DATETIME.match(cell):
            return norm_time(cell)
        if re.fullmatch(r'-?\d{16,19}', cell):
            return int(cell)
        return cell
    if isinstance(cell, list):
        return [norm(c) for c in cell]
    if isinstance(cell, dict):
        return {k: norm(v) for k, v in cell.items()}
    return cell


def table(result):
    columns = result.get('columns') or []
    names = [c['name'] if isinstance(c, dict) else c for c in columns]
    rows = []
    for row in result.get('rows') or []:
        if isinstance(row, dict):
            row = [row.get(n) for n in names]
        rows.append([norm(c) for c in row])
    return names, rows


def key(row):
    return json.dumps(row, sort_keys=True, default=str)


def compare(query, a, b):
    if 'error' in a or 'error' in b:
        if 'error' in a and 'error' in b:
            return 'both-error', ''
        if 'error' in a:
            return 'v1-error', a['error']
        return 'v2-error', b['error']
    na, ra = table(a)
    nb, rb = table(b)
    if na != nb:
        return 'names', '%s != %s' % (na, nb)
    if not ORDERED.search(query):
        ra = sorted(ra, key=key)
        rb = sorted(rb, key=key)
    if len(ra) != len(rb):
        return 'rows', 'v1 %d rows, v2 %d rows' % (len(ra), len(rb))
    for i, (x, y) in enumerate(zip(ra, rb)):
        if key(x) != key(y):
            return 'values', 'row %d:\n      v1 %s\n      v2 %s' % (i, key(x)[:600], key(y)[:600])
    return 'match', ''


def corpus(path):
    entries, name, lines = [], None, []
    for line in open(path, encoding='utf-8'):
        m = re.match(r'^// name: (.+)$', line.rstrip('\n'))
        if m:
            if name and ''.join(lines).strip():
                entries.append((name, ''.join(lines).strip()))
            name, lines = m.group(1).strip(), []
        else:
            lines.append(line)
    if name and ''.join(lines).strip():
        entries.append((name, ''.join(lines).strip()))
    return entries


def main():
    path, v1, v2 = sys.argv[1:4]
    only = sys.argv[sys.argv.index('--only') + 1] if '--only' in sys.argv else None
    record = sys.argv[sys.argv.index('--record') + 1] if '--record' in sys.argv else None
    show = '--show' in sys.argv
    golden = None
    if not v1.startswith('http'):
        with open(v1, encoding='utf-8') as f:
            golden = json.load(f)
    recorded = {}
    counts = {}
    for name, query in corpus(path):
        if only and only not in name:
            continue
        if golden is not None:
            entry = golden.get(name)
            a = entry['response'] if entry and entry['query'] == query else {'error': 'no golden for this query'}
        else:
            a = run(v1, query)
        recorded[name] = {'query': query, 'response': a}
        b = run(v2, query)
        status, detail = compare(query, a, b)
        counts[status] = counts.get(status, 0) + 1
        if status != 'match' and status != 'both-error':
            print('%-9s %s: %s' % (status, name, detail))
            if show:
                print('    ' + query.replace('\n', '\n    '))
        elif show and status == 'both-error':
            print('both-err  %s: v1 %s | v2 %s' % (name, a['error'], b['error']))
    if record:
        with open(record, 'w', encoding='utf-8') as f:
            json.dump(recorded, f, ensure_ascii=False, sort_keys=True, separators=(',', ':'))
            f.write('\n')
    total = sum(counts.values())
    print('\n' + ', '.join('%s %d' % kv for kv in sorted(counts.items())) + ' of %d' % total)


main()
