"""Extract KQL examples and their published output tables from saved
learn.microsoft.com Kusto query pages (one .html file per page). It is the
HTML twin of extract.py, for when the docs repository is not available.
The pages are read as data only.
Usage: python3 -I extract_html.py <pages-dir> > examples.json
"""
import html, json, os, re, sys

root = sys.argv[1]
code_re = re.compile(r'<pre><code class="lang-kusto">(.*?)</code></pre>', re.S)
table_re = re.compile(r'<table>(.*?)</table>', re.S)
marker_re = re.compile(r'<strong>Output</strong>|<h\d[^>]*>\s*Output\s*</h\d>|Output:', re.I)


def text(fragment):
    fragment = re.sub(r'<br\s*/?>', '', fragment)
    return html.unescape(re.sub(r'<[^>]+>', '', fragment)).strip()


def cells(row, tag):
    return [text(c) for c in re.findall(r'<%s[^>]*>(.*?)</%s>' % (tag, tag), row, re.S)]


out = []
for name in sorted(os.listdir(root)):
    if not name.endswith('.html'):
        continue
    page = open(os.path.join(root, name), encoding='utf-8', errors='replace').read()
    start = page.find('<main')
    page = page[start:] if start >= 0 else page
    blocks = list(code_re.finditer(page))
    for i, block in enumerate(blocks):
        end = blocks[i + 1].start() if i + 1 < len(blocks) else len(page)
        tail = page[block.end():end]
        marker = marker_re.search(tail)
        if not marker:
            continue
        table = table_re.search(tail, marker.end())
        if not table:
            continue
        rows = re.findall(r'<tr>(.*?)</tr>', table.group(1), re.S)
        if not rows:
            continue
        header = cells(rows[0], 'th')
        if not header:
            continue
        body = [cells(r, 'td') for r in rows[1:]]
        query = html.unescape(block.group(1)).strip()
        out.append({'file': name[:-5] + '.md', 'query': query, 'columns': header, 'rows': body})
json.dump(out, sys.stdout, ensure_ascii=False)
