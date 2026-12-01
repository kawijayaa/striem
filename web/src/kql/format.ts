/**
 * formatQuery puts each pipeline operator on its own line, indented by its
 * nesting depth, and each let statement on its own line. String literals
 * and comments are kept exactly; queries separated by blank lines stay
 * separate.
 */
export function formatQuery(document: string): string {
  return document.split(/\n[ \t]*\n/)
    .map(block => block.trim() ? formatBlock(block) : '')
    .filter(block => block !== '')
    .join('\n\n');
}

type Segment = { opaque: boolean; text: string; comment?: boolean };

// segments splits a query into code and opaque spans: string literals
// (quoted, verbatim @"…", and ``` multi-line) and // comments.
function segments(text: string): Segment[] {
  const parts: Segment[] = [];
  let code = '';
  let index = 0;
  const flush = () => {
    if (code) parts.push({ opaque: false, text: code });
    code = '';
  };
  while (index < text.length) {
    const character = text[index]!;
    if (text.startsWith('//', index)) {
      flush();
      const end = text.indexOf('\n', index);
      const stop = end < 0 ? text.length : end;
      parts.push({ opaque: true, comment: true, text: text.slice(index, stop).trimEnd() });
      index = stop;
      continue;
    }
    if (text.startsWith('```', index)) {
      flush();
      const end = text.indexOf('```', index + 3);
      const stop = end < 0 ? text.length : end + 3;
      parts.push({ opaque: true, text: text.slice(index, stop) });
      index = stop;
      continue;
    }
    const verbatim = (character === '@' || character === 'h' || character === 'H') && (text[index + 1] === '"' || text[index + 1] === "'")
      && !/[A-Za-z0-9_]/.test(text[index - 1] ?? '');
    if (character === '"' || character === "'" || verbatim) {
      flush();
      const start = index;
      const quote = verbatim ? text[index + 1]! : character;
      const raw = character === '@';
      index += verbatim ? 2 : 1;
      while (index < text.length) {
        const current = text[index]!;
        if (!raw && current === '\\') {
          index += 2;
          continue;
        }
        if (current === quote) {
          // Verbatim strings escape a quote by doubling it.
          if (raw && text[index + 1] === quote) {
            index += 2;
            continue;
          }
          index++;
          break;
        }
        if (current === '\n' && !raw) break;
        index++;
      }
      parts.push({ opaque: true, text: text.slice(start, index) });
      continue;
    }
    code += character;
    index++;
  }
  flush();
  return parts;
}

function formatBlock(block: string): string {
  let output = '';
  let depth = 0;
  const newline = () => {
    output = output.replace(/[ \t]+$/, '');
    if (!output.endsWith('\n') && output !== '') output += '\n';
  };
  for (const part of segments(block)) {
    if (part.opaque) {
      if (part.comment && output !== '' && !output.endsWith('\n')) output = `${output.trimEnd()} `;
      output += part.text;
      // A comment runs to the end of its line.
      if (part.comment) output += '\n';
      continue;
    }
    for (let index = 0; index < part.text.length; index++) {
      const character = part.text[index]!;
      if (character === '(' || character === '[' || character === '{') depth++;
      if (character === ')' || character === ']' || character === '}') depth = Math.max(0, depth - 1);
      if (character === '|') {
        newline();
        output += `${'    '.repeat(depth)}| `;
        while (/\s/.test(part.text[index + 1] ?? '')) index++;
        continue;
      }
      if (/\s/.test(character)) {
        // Runs of whitespace, including line breaks, become one space.
        if (output !== '' && !/[\s(\[]$/.test(output)) output += ' ';
        continue;
      }
      if (character === ';' && depth === 0) {
        output = output.trimEnd() + ';';
        newline();
        while (/\s/.test(part.text[index + 1] ?? '')) index++;
        continue;
      }
      if ((character === ')' || character === ']') && output.endsWith(' ') && !output.endsWith('\n ')) output = output.trimEnd();
      output += character;
    }
  }
  return output.split('\n').map(line => line.trimEnd()).filter((line, index, lines) => line !== '' || index < lines.length - 1).join('\n').trim();
}
