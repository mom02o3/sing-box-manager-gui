// 判断设置表单与已保存设置之间的差异，用于"未保存"提示。
// 需要深比较：表单里改的都是嵌套对象（hosts、gateway 等），引用比较会把"改了又改回去"也算成未保存。

type Json = null | boolean | number | string | Json[] | { [key: string]: Json };

// 键顺序稳定化，保证后端返回顺序与表单展开顺序不同也能得到相同结果。
// 缺失、undefined 与 null 一律视为"未设置"，避免后端省略字段时被误判成未保存修改。
export function stableStringify(value: unknown): string {
  const normalize = (input: unknown): Json => {
    if (input === null || input === undefined) return null;
    if (Array.isArray(input)) return input.map(normalize);
    if (typeof input === 'object') {
      const entries = Object.entries(input as Record<string, unknown>)
        .map(([key, item]) => [key, normalize(item)] as const)
        .filter(([, item]) => item !== null)
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
      return Object.fromEntries(entries);
    }
    if (typeof input === 'number' && !Number.isFinite(input)) return String(input);
    return input as Json;
  };
  return JSON.stringify(normalize(value));
}

export function settingsEqual(a: unknown, b: unknown): boolean {
  return stableStringify(a) === stableStringify(b);
}

// 返回发生变化的顶层字段名，便于界面告诉用户到底改了什么。
export function changedSettingKeys(current: unknown, saved: unknown): string[] {
  if (current === null || current === undefined || saved === null || saved === undefined) return [];
  const left = current as Record<string, unknown>;
  const right = saved as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  const changed: string[] = [];
  keys.forEach((key) => {
    if (!settingsEqual(left[key], right[key])) changed.push(key);
  });
  return changed.sort();
}
