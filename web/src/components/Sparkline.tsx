// Sparkline is a tiny inline line chart used in bench cells and run
// summaries. No axes, no legend; just a smooth path with an optional
// highlight dot at the last sample.

export interface SparklineProps {
  values: number[];
  width?: number;
  height?: number;
  stroke?: string;
  fill?: string;
  dot?: boolean;
  // yMin/yMax let the parent fix the range across a row of sparklines
  // so they compare visually. If unset we auto-fit to the data.
  yMin?: number;
  yMax?: number;
}

export function Sparkline({
  values,
  width = 90,
  height = 22,
  stroke = 'var(--accent)',
  fill = 'none',
  dot = true,
  yMin,
  yMax,
}: SparklineProps) {
  if (values.length < 2) {
    return <svg width={width} height={height} aria-hidden />;
  }
  const lo = yMin ?? Math.min(...values);
  const hi = yMax ?? Math.max(...values);
  const range = Math.max(0.0001, hi - lo);
  const step = width / (values.length - 1);
  const pts = values.map((v, i) => {
    const x = i * step;
    const y = height - ((v - lo) / range) * height;
    return `${x.toFixed(1)},${y.toFixed(1)}`;
  });
  const d = `M ${pts.join(' L ')}`;
  const last = values[values.length - 1];
  const lastX = (values.length - 1) * step;
  const lastY = height - ((last - lo) / range) * height;
  return (
    <svg className="sparkline" width={width} height={height} aria-hidden>
      {fill !== 'none' && (
        <path d={`${d} L ${lastX.toFixed(1)},${height} L 0,${height} Z`} fill={fill} opacity={0.3} />
      )}
      <path d={d} fill="none" stroke={stroke} strokeWidth={1.4} strokeLinejoin="round" />
      {dot && <circle cx={lastX} cy={lastY} r={1.8} fill={stroke} />}
    </svg>
  );
}
