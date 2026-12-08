interface DiffLine {
  number: number;
  text: string;
}

interface DiffRow {
  current?: DiffLine;
  candidate?: DiffLine;
  changed?: boolean;
}

export interface ConfigSplitDiff {
  hunks?: DiffRow[][];
  added: number;
  removed: number;
  truncated?: boolean;
  clipped?: boolean;
  unavailable?: 'invalid_json' | 'too_complex';
}

function DiffCell({ line, marker }: { line?: DiffLine; marker?: '-' | '+' }) {
  const color = marker === '-'
    ? 'bg-rose-100 text-rose-950 dark:bg-rose-950/60 dark:text-rose-100'
    : marker === '+'
      ? 'bg-emerald-100 text-emerald-950 dark:bg-emerald-950/60 dark:text-emerald-100'
      : line ? '' : 'bg-zinc-100 dark:bg-white/[0.04]';

  return (
    <td className={`align-top first:border-r border-zinc-200 dark:border-white/10 ${color}`}>
      {line && (
        <div className="flex py-0.5 pr-2 leading-relaxed">
          <span className="w-[7.5ch] shrink-0 pr-1 text-right tabular-nums text-zinc-500 dark:text-zinc-400">{line.number}</span>
          <span className="w-3 shrink-0 text-center" aria-hidden="true">{marker}</span>
          {marker && <span className="sr-only">{marker === '-' ? '删除' : '新增'}</span>}
          <code className="min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]">{line.text}</code>
        </div>
      )}
    </td>
  );
}

function hunkRange(rows: DiffRow[], side: 'current' | 'candidate') {
  const numbers = rows.flatMap((row) => row[side] ? [row[side].number] : []);
  return `${numbers[0] ?? 0},${numbers.length}`;
}

export default function ConfigDiffView({ split }: { split?: ConfigSplitDiff }) {
  let message: string | undefined;
  if (!split) message = '当前服务未返回行差异，可在下方展开原文预览。';
  else if (split.unavailable === 'invalid_json') message = '有配置无法解析为 JSON，无法生成脱敏差异。';
  else if (split.unavailable === 'too_complex') message = '改动较多，超出逐行对齐范围。可在下方下载两个版本的完整脱敏 JSON。';
  else if (!split.hunks?.length) message = '脱敏后没有可显示的行差异。原始配置的变化可能来自敏感字段或 JSON 格式。';

  return (
    <section aria-label="配置差异" className="min-w-0 overflow-hidden rounded border border-zinc-200 bg-white text-zinc-800 shadow-sm dark:border-white/10 dark:bg-[#0b0c10] dark:text-zinc-200">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-zinc-200 px-3 py-2 dark:border-white/10">
        <h2 className="font-semibold">配置差异</h2>
        {split?.hunks?.length ? (
          <div className="flex gap-3 tabular-nums">
            <span className="text-emerald-700 dark:text-emerald-300">+{split.added} 新增</span>
            <span className="text-rose-700 dark:text-rose-300">−{split.removed} 删除</span>
          </div>
        ) : null}
      </div>
      {message ? <p className="px-3 py-3 text-zinc-600 dark:text-zinc-400">{message}</p> : (
        <>
          {(split?.truncated || split?.clipped) && (
            <p className="border-b border-amber-200 bg-amber-50 px-3 py-2 text-amber-900 dark:border-amber-500/20 dark:bg-amber-950/40 dark:text-amber-200">
              {split.truncated && '差异较多，仅显示开头的差异块和上下文。'}
              {split.clipped && '超长行以省略号标记截取位置。'}
              可在下方查看完整脱敏 JSON。
            </p>
          )}
          <div role="region" aria-label="双栏配置差异" tabIndex={0} className="max-h-[60vh] overflow-auto focus-visible:outline focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-orange-500">
            <table className="w-full table-fixed text-left text-[11px]">
              <thead className="sticky top-0 z-10 bg-zinc-100 text-xs dark:bg-[#14161d]">
                <tr>
                  <th scope="col" className="w-1/2 border-r border-zinc-200 px-2 py-2 dark:border-white/10">当前已生效配置</th>
                  <th scope="col" className="w-1/2 px-2 py-2">候选配置</th>
                </tr>
              </thead>
              {split?.hunks?.map((rows) => {
                const range = `@@ -${hunkRange(rows, 'current')} +${hunkRange(rows, 'candidate')} @@`;
                return (
                  <tbody key={range}>
                    <tr>
                      <td colSpan={2} className="border-y border-sky-100 bg-sky-50 px-2 py-1 text-sky-800 dark:border-sky-500/10 dark:bg-sky-950/50 dark:text-sky-300">{range}</td>
                    </tr>
                    {rows.map((row) => (
                      <tr key={`${row.current?.number ?? ''}/${row.candidate?.number ?? ''}`}>
                        <DiffCell line={row.current} marker={row.changed && row.current ? '-' : undefined} />
                        <DiffCell line={row.candidate} marker={row.changed && row.candidate ? '+' : undefined} />
                      </tr>
                    ))}
                  </tbody>
                );
              })}
            </table>
          </div>
        </>
      )}
    </section>
  );
}
