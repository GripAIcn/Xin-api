import { useEffect, useRef, useState, type PointerEvent } from 'react'

interface TrendPoint {
  label: string
  title: string
  values: number[]
}

interface TrendChartProps {
  label: string
  points: TrendPoint[]
  colors: string[]
  formatValue: (value: number) => string
  height?: number
}

function axisMaximum(value: number) {
  if (value <= 0) return 1
  const magnitude = 10 ** Math.floor(Math.log10(value))
  const step = [1, 2, 2.5, 5, 10].find((n) => value <= n * magnitude) ?? 10
  return step * magnitude
}

export default function TrendChart({
  label,
  points,
  colors,
  formatValue,
  height = 200,
}: TrendChartProps) {
  const container = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(320)
  const [selectedIndex, setSelectedIndex] = useState(0)
  useEffect(() => {
    const node = container.current
    if (!node) return
    const measure = () => setWidth(Math.max(1, node.clientWidth))
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => observer.disconnect()
  }, [])

  const last = points.length - 1
  const selected = Math.min(selectedIndex, last)
  const current = points[selected]
  const max = axisMaximum(points.reduce((v, p) => Math.max(v, ...p.values), 0))
  const left = Math.max(50, formatValue(max).length * 7 + 8)
  const plotWidth = Math.max(1, width - left - 12)
  const bottom = height - 25
  const x = (i: number) => left + (last > 0 ? i / last : 0.5) * plotWidth
  const y = (v: number) => bottom - (v / max) * (bottom - 12)
  const tickCount = Math.min(points.length, 6, Math.max(2, Math.floor(plotWidth / 88)))
  const showPoint = (event: PointerEvent<SVGSVGElement>) => {
    const offset = event.clientX - event.currentTarget.getBoundingClientRect().left
    setSelectedIndex(Math.max(0, Math.min(last, Math.round(((offset - left) / plotWidth) * last))))
  }

  return (
    <div ref={container} className="w-full min-w-0 space-y-1">
      {current && (
        <>
          <svg
            className="block w-full"
            height={height}
            role="img"
            aria-label={label}
            onPointerDown={showPoint}
            onPointerMove={showPoint}
          >
            {[0, 0.25, 0.5, 0.75, 1].map((ratio) => (
              <g key={ratio}>
                <line
                  x1={left}
                  x2={left + plotWidth}
                  y1={y(ratio * max)}
                  y2={y(ratio * max)}
                  stroke="var(--color-border)"
                  strokeDasharray={ratio === 0 ? undefined : '3 4'}
                />
                <text
                  x={left - 6}
                  y={y(ratio * max)}
                  textAnchor="end"
                  dominantBaseline="middle"
                  fontSize={12}
                  fill="var(--color-muted-foreground)"
                >
                  {formatValue(ratio * max)}
                </text>
              </g>
            ))}
            {Array.from({ length: tickCount }, (_, tick) => {
              const i = tickCount === 1 ? 0 : Math.round((tick / (tickCount - 1)) * last)
              const anchor =
                tickCount === 1
                  ? 'middle'
                  : tick === 0
                    ? 'start'
                    : tick === tickCount - 1
                      ? 'end'
                      : 'middle'
              return (
                <text
                  key={i}
                  x={x(i)}
                  y={height - 5}
                  textAnchor={anchor}
                  fontSize={12}
                  fill="var(--color-muted-foreground)"
                >
                  {points[i]?.label}
                </text>
              )
            })}
            {colors.map((color, series) => {
              const line = points
                .map(
                  (point, i) =>
                    `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)},${y(point.values[series]!).toFixed(1)}`,
                )
                .join(' ')
              return (
                <g key={color}>
                  {colors.length === 1 && (
                    <path
                      d={`${line} L${x(last)},${bottom} L${x(0)},${bottom} Z`}
                      fill={color}
                      fillOpacity={0.12}
                    />
                  )}
                  <path
                    d={line}
                    fill="none"
                    stroke={color}
                    strokeWidth={2}
                    strokeLinejoin="round"
                  />
                  <circle cx={x(selected)} cy={y(current.values[series]!)} r={4} fill={color} />
                </g>
              )
            })}
          </svg>
          {last > 0 && (
            <input
              className="block h-6 w-full cursor-pointer accent-primary"
              type="range"
              min={0}
              max={last}
              step={1}
              value={selected}
              onChange={(event) => setSelectedIndex(event.currentTarget.valueAsNumber)}
              aria-label={`${label}时间点`}
              aria-valuetext={current.title}
            />
          )}
          <p className="text-sm tabular-nums text-muted-foreground">{current.title}</p>
        </>
      )}
    </div>
  )
}
