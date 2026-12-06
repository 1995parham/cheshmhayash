import { useId } from "react";

// LineChart — a small hand-rolled accessible SVG chart (no chart
// dependency, matching TopologyGraph's approach). Up to two series over
// shared time axis. Accessibility: the SVG carries a descriptive
// aria-label and a <details> data table with the same numbers, so the
// trend is readable without seeing the line. Series are distinguished by
// color AND dash pattern, never by color alone. Gaps (missing samples)
// and resource resets break the line instead of drawing through them.

export interface ChartSeries {
  label: string;
  color: string;
  /** [unix_ms, value] pairs, ascending in time. */
  points: [number, number][];
  dashed?: boolean;
}

interface Props {
  title: string;
  series: ChartSeries[];
  /** unix_ms boundaries where the resource was recreated. */
  resets?: number[];
  /** Formats values for labels and the data table (e.g. bytes()). */
  formatY?: (v: number) => string;
  height?: number;
  /** Shown instead of the chart when every series is empty. */
  emptyText?: string;
}

const W = 720;
const PAD = { top: 14, right: 12, bottom: 26, left: 56 };

export function LineChart({
  title,
  series,
  resets = [],
  formatY = (v) => String(Math.round(v * 100) / 100),
  height = 220,
  emptyText = "no samples in this window yet",
}: Props) {
  const tableId = useId();
  const live = series.filter((s) => s.points.length > 0);
  const all = live.flatMap((s) => s.points);
  if (all.length === 0) {
    return (
      <figure className="linechart">
        <figcaption className="linechart-title">{title}</figcaption>
        <div className="linechart-empty muted">{emptyText}</div>
      </figure>
    );
  }

  let tMin = Number.POSITIVE_INFINITY;
  let tMax = Number.NEGATIVE_INFINITY;
  let vMax = 0;
  let vMin = 0;
  for (const [t, v] of all) {
    tMin = Math.min(tMin, t);
    tMax = Math.max(tMax, t);
    vMax = Math.max(vMax, v);
    vMin = Math.min(vMin, v);
  }
  if (tMax === tMin) tMax = tMin + 1; // one sample: fake a span
  // The domain always covers zero and both signs: a negative sample must
  // render inside the plot, never below the axis where it disappears.
  const lo = vMin < 0 ? vMin * 1.08 : 0;
  const hi = vMax > 0 ? vMax * 1.08 : lo + 1;

  const plotW = W - PAD.left - PAD.right;
  const plotH = height - PAD.top - PAD.bottom;
  const x = (t: number) => PAD.left + ((t - tMin) / (tMax - tMin)) * plotW;
  const y = (v: number) => PAD.top + plotH - ((v - lo) / (hi - lo)) * plotH;

  // Break lines at gaps: a jump larger than 3× the median spacing is a
  // missing sample, not a slope. Resets always break.
  const paths = live.map((s) => ({
    ...s,
    d: buildPath(s.points, x, y, resets),
    last: s.points[s.points.length - 1],
    first: s.points[0],
  }));

  const summary = paths
    .map(
      (p) =>
        `${p.label} ${formatY(p.first?.[1] ?? 0)} to ${formatY(p.last?.[1] ?? 0)} over ` +
        `${Math.round(((p.last?.[0] ?? 0) - (p.first?.[0] ?? 0)) / 60000)} minutes`,
    )
    .join("; ");

  return (
    <figure className="linechart">
      <figcaption className="linechart-title">
        {title}
        <span className="linechart-legend">
          {paths.map((p) => (
            <span key={p.label}>
              <svg width="22" height="8" aria-hidden="true">
                <line
                  x1="0"
                  y1="4"
                  x2="22"
                  y2="4"
                  stroke={p.color}
                  strokeWidth="2"
                  strokeDasharray={p.dashed ? "5 3" : undefined}
                />
              </svg>
              {p.label}{" "}
              <span title="value at the start of the window">
                <span className="muted">{formatY(p.first?.[1] ?? 0)}</span> →{" "}
              </span>
              <b title="latest value">{formatY(p.last?.[1] ?? 0)}</b>
            </span>
          ))}
        </span>
      </figcaption>

      <svg
        className="linechart-svg"
        viewBox={`0 0 ${W} ${height}`}
        role="img"
        aria-label={`${title}: ${summary}. See the data table below.`}
        aria-describedby={tableId}
      >
        {/* y axis: zero and max gridlines */}
        <line
          x1={PAD.left}
          y1={PAD.top}
          x2={PAD.left}
          y2={PAD.top + plotH}
          className="chart-axis"
        />
        <line
          x1={PAD.left}
          y1={PAD.top + plotH}
          x2={PAD.left + plotW}
          y2={PAD.top + plotH}
          className="chart-axis"
        />
        <line
          x1={PAD.left}
          y1={PAD.top}
          x2={PAD.left + plotW}
          y2={PAD.top}
          className="chart-grid"
        />
        {lo < 0 ? (
          // Zero line when the domain dips below it, so negative values
          // read against a reference instead of floating.
          <g>
            <line x1={PAD.left} y1={y(0)} x2={PAD.left + plotW} y2={y(0)} className="chart-grid" />
            <text x={PAD.left - 6} y={y(0) + 4} textAnchor="end" className="chart-tick">
              0
            </text>
          </g>
        ) : null}
        <text x={PAD.left - 6} y={PAD.top + 4} textAnchor="end" className="chart-tick">
          {formatY(vMax)}
        </text>
        <text x={PAD.left - 6} y={PAD.top + plotH + 4} textAnchor="end" className="chart-tick">
          {lo < 0 ? formatY(vMin) : "0"}
        </text>

        {/* x axis: start and end times */}
        <text x={PAD.left} y={height - 6} className="chart-tick">
          {clock(tMin)}
        </text>
        <text x={PAD.left + plotW} y={height - 6} textAnchor="end" className="chart-tick">
          {clock(tMax)}
        </text>

        {/* reset boundaries */}
        {resets
          .filter((t) => t >= tMin && t <= tMax)
          .map((t) => (
            <g key={t}>
              <line x1={x(t)} y1={PAD.top} x2={x(t)} y2={PAD.top + plotH} className="chart-reset" />
              <text x={x(t) + 3} y={PAD.top + 10} className="chart-reset-label">
                reset
              </text>
            </g>
          ))}

        {/* series */}
        {paths.map((p) => (
          <path
            key={p.label}
            d={p.d}
            fill="none"
            stroke={p.color}
            strokeWidth="2"
            strokeDasharray={p.dashed ? "5 3" : undefined}
            strokeLinejoin="round"
          />
        ))}

        {/* start-of-line values: a dot and the number where each line
            begins, so the chart reads without the data table. Labels
            alternate above/below the point to dodge collisions. */}
        {paths.map((p, i) => {
          const [t0, v0] = p.first ?? [0, 0];
          return (
            <g key={`start-${p.label}`}>
              <circle cx={x(t0)} cy={y(v0)} r="2.5" fill={p.color} />
              <text
                x={x(t0) + 5}
                y={y(v0) + (i % 2 ? 12 : -6)}
                className="chart-tick"
                style={{ fill: p.color }}
              >
                {formatY(v0)}
              </text>
            </g>
          );
        })}
      </svg>

      <details className="linechart-data">
        <summary>data table</summary>
        <table id={tableId}>
          <thead>
            <tr>
              <th>time</th>
              {live.map((s) => (
                <th key={s.label}>{s.label}</th>
              ))}
            </tr>
          </thead>
          <tbody>{tableRows(paths, formatY)}</tbody>
        </table>
      </details>
    </figure>
  );
}

// buildPath renders one series as an SVG path with M/L segments, cut at
// resets and at sampling gaps.
function buildPath(
  points: [number, number][],
  x: (t: number) => number,
  y: (v: number) => number,
  resets: number[],
): string {
  if (points.length === 0) return "";
  const dts: number[] = [];
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1];
    const b = points[i];
    if (a && b) dts.push(b[0] - a[0]);
  }
  dts.sort((a, b) => a - b);
  const median = dts[Math.floor(dts.length / 2)] ?? 10_000;
  const gap = Math.max(3 * median, 30_000);

  let d = "";
  let pen = false;
  let prev: number | undefined; // the previous point's time
  for (const [t, v] of points) {
    const p = prev;
    const cut = p !== undefined && (t - p > gap || resets.some((r) => r > p && r <= t));
    if (p === undefined || cut) {
      d += `M ${x(t).toFixed(1)} ${y(v).toFixed(1)} `;
      pen = true;
    } else if (pen) {
      d += `L ${x(t).toFixed(1)} ${y(v).toFixed(1)} `;
    }
    prev = t;
  }
  return d;
}

// tableRows downsamples to ~12 rows so the fallback table stays
// skimmable.
function tableRows(
  paths: ({ points: [number, number][] } & Record<string, unknown>)[],
  formatY: (v: number) => string,
) {
  const first = paths[0];
  const n = first?.points.length ?? 0;
  if (!first || n === 0) return null;
  const step = Math.max(1, Math.floor(n / 12));
  const rows: number[] = [];
  for (let i = 0; i < n; i += step) rows.push(i);
  if (rows[rows.length - 1] !== n - 1) rows.push(n - 1);
  return rows.map((i) => (
    <tr key={i}>
      <td>{clock(first.points[i]?.[0] ?? 0)}</td>
      {paths.map((p) => (
        <td key={String(p.label)}>{formatY(p.points[i]?.[1] ?? 0)}</td>
      ))}
    </tr>
  ));
}

function clock(t: number): string {
  return new Date(t).toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}
