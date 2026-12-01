/** A scalar inside a dynamic value, with the KQL that reaches it. */
export interface JSONField {
  /** Display path, such as details.nested.ok or tags[0]. */
  path: string;
  /** KQL expression for the value, such as details["user name"] or tags[0]. */
  expression: string;
  value: unknown;
  /** True below the top level, where the value is dynamic. */
  nested: boolean;
}

const identifier = /^[A-Za-z_][A-Za-z0-9_]*$/;
const maxFields = 2000;

function member(base: string, key: string): string {
  if (identifier.test(key)) return base ? `${base}.${key}` : key;
  const quoted = `[${JSON.stringify(key)}]`;
  return base ? `${base}${quoted}` : `[${JSON.stringify(key)}]`;
}

/**
 * jsonFields flattens value into its scalar leaves. base names the column
 * value came from; without it, value is a result row whose top-level keys
 * are columns.
 */
export function jsonFields(value: unknown, base = ''): JSONField[] {
  const fields: JSONField[] = [];
  const visit = (current: unknown, path: string, expression: string, depth: number) => {
    if (fields.length >= maxFields) return;
    if (Array.isArray(current)) {
      current.forEach((item, index) => visit(item, `${path}[${index}]`, `${expression}[${index}]`, depth + 1));
      return;
    }
    if (current !== null && typeof current === 'object' && !isRawJSON(current)) {
      for (const [key, item] of Object.entries(current)) {
        visit(item, path ? `${path}.${key}` : key, expression ? member(expression, key) : topLevel(key), depth + 1);
      }
      return;
    }
    if (!path) return;
    fields.push({ path, expression, value: current, nested: Boolean(base) || depth > 1 });
  };
  visit(value, base, base ? topLevel(base) : '', 0);
  return fields;
}

// Top-level names are columns, which need brackets only when they are not
// identifiers.
function topLevel(name: string): string {
  return identifier.test(name) ? name : `[${JSON.stringify(name)}]`;
}

// Browsers with JSON.rawJSON keep big integers as raw JSON objects.
function isRawJSON(value: object): boolean {
  const json = JSON as unknown as { isRawJSON?: (value: unknown) => boolean };
  return typeof json.isRawJSON === 'function' && json.isRawJSON(value);
}

/**
 * fieldFilterTarget is what a pivot compares: nested values are dynamic,
 * so they compare as text, which matches numbers, Booleans and strings.
 */
export function fieldFilterTarget(field: JSONField): { expression: string; value: unknown } {
  if (!field.nested || field.value === null || field.value === undefined) return { expression: field.expression, value: field.value };
  return { expression: `tostring(${field.expression})`, value: typeof field.value === 'string' ? field.value : JSON.stringify(field.value) };
}

/** jsonPreview is a one-line summary of a dynamic value for a table cell. */
export function jsonPreview(value: unknown, limit = 80): string {
  const text = JSON.stringify(value) ?? String(value);
  return text.length > limit ? `${text.slice(0, limit - 1)}…` : text;
}
