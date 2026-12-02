import assert from 'node:assert/strict'
import { test } from 'node:test'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

import DashboardTrendChart, { type TrendSeries } from '../src/components/DashboardTrendChart'

function renderSeries(
  labels: string[],
  series: TrendSeries[],
  kind: 'line' | 'stacked-bar' = 'line',
) {
  return renderToStaticMarkup(
    <DashboardTrendChart
      labels={labels}
      series={series}
      kind={kind}
      ariaLabel="Token 用量趋势"
      integerTicks
      formatValue={String}
      formatPointValue={(value) => value.toLocaleString('en-US')}
    />,
  )
}

test('多序列折线按缺失样本分段，保留孤立实值与真实零值', () => {
  const result = renderSeries(
    ['00时', '01时', '02时', '03时', '04时'],
    [
      { label: '输入', color: 'blue', values: [1200, 900, null, 0, 15] },
      { label: '缓存', color: 'teal', values: [null, null, 10, null, null] },
    ],
  )
  assert.doesNotMatch(result, /linearGradient|fill="url\(#|NaN|Infinity/)
  const paths = [...result.matchAll(/<path d="([^"]*)" fill="none" stroke="([^"]*)"/g)]
  assert.deepEqual(
    paths.map((path) => [path[2], path[1]!.match(/[ML]/g)]),
    [
      ['blue', ['M', 'L', 'M', 'L']],
      ['teal', ['M']],
    ],
  )
  assert.match(result, /<circle [^>]*fill="teal"/)
  assert.match(result, /aria-label="Token 用量趋势时间点"/)
  assert.match(result, /aria-valuetext="00时 · 输入 1,200 · 缓存 暂无数据"/)
})

test('多序列在单时间点展示各项明细，空样本与零值分别呈现', () => {
  const labels = ['08:00']
  const hasZero = renderSeries(labels, [
    { label: '输入', color: 'blue', values: [0] },
    { label: '缓存', color: 'teal', values: [null] },
  ])
  assert.match(hasZero, /aria-label="Token 用量趋势，08:00 · 输入 0 · 缓存 暂无数据"/)
  assert.match(hasZero, /<circle [^>]*fill="blue"/)
  assert.doesNotMatch(hasZero, /type="range"|<circle [^>]*fill="teal"/)
  for (const empty of [
    renderSeries([], []),
    renderSeries(labels, []),
    renderSeries(labels, [{ label: '缓存', color: 'teal', values: [null] }]),
  ]) {
    assert.match(empty, /暂无数据/)
    assert.doesNotMatch(empty, /<path|type="range"/)
  }
})

test('命中率使用固定的 0 到 100% 纵轴并保留缺失样本', () => {
  const result = renderToStaticMarkup(
    <DashboardTrendChart
      labels={['08:00', '09:00', '10:00']}
      series={[{ label: '命中率', color: 'purple', values: [null, 0, 0.12] }]}
      kind="line"
      maxValue={1}
      formatValue={(value) => `${value * 100}%`}
      ariaLabel="缓存命中率"
    />,
  )
  for (const tick of ['0%', '25%', '50%', '75%', '100%']) {
    assert.ok(result.includes(`>${tick}</text>`))
  }
  assert.match(result, /aria-valuetext="08:00 · 命中率 暂无数据"/)
})

test('按时间堆叠可见 Token 正值，纵轴与提示随图例选择更新', () => {
  const labels = ['08:00', '09:00', '10:00', '11:00']
  const input = { label: '输入', color: 'blue', values: [6000, null, 0, 3000] }
  const output = { label: '输出', color: 'teal', values: [4000, null, 0, 0] }
  const cached = { label: '缓存', color: 'red', values: [null, null, 0, null] }
  const result = renderSeries(labels, [input, output, cached], 'stacked-bar')
  assert.doesNotMatch(result, /<path|<circle|linearGradient|NaN|Infinity/)
  assert.match(result, />10000<\/text>/)
  assert.match(
    result,
    /aria-valuetext="08:00 · 输入 6,000 · 输出 4,000 · 缓存 暂无数据 · 合计（已知项） 10,000"/,
  )
  const rects = [
    ...result.matchAll(
      /<rect x="([^"]+)" y="([^"]+)" width="([^"]+)" height="([^"]+)" fill="([^"]+)"/g,
    ),
  ]
  assert.deepEqual(
    rects.map(([, , , , , color]) => color),
    ['blue', 'teal', 'blue'],
  )
  const [bottom, top, later] = rects
  assert.equal(bottom![1], top![1])
  assert.equal(Number(top![2]) + Number(top![4]), Number(bottom![2]))
  assert.equal(Number(bottom![4]) / Number(top![4]), 6 / 4)
  assert.ok(Number(later![1]) > Number(bottom![1]) + Number(bottom![3]))
  const filtered = renderSeries(labels, [output], 'stacked-bar')
  assert.match(filtered, />4000<\/text>/)
  assert.doesNotMatch(filtered, />10000<\/text>|fill="blue"/)
  assert.match(filtered, /aria-valuetext="08:00 · 输出 4,000 · 合计 4,000"/)
})

test('单时间点柱宽有上限，零和缺失值保留在提示内', () => {
  const series = [
    { label: '输入', color: 'blue', values: [25] },
    { label: '输出', color: 'teal', values: [0] },
    { label: '缓存', color: 'red', values: [null] },
  ]
  const result = renderSeries(['08:00'], series, 'stacked-bar')
  assert.match(
    result,
    /aria-label="Token 用量趋势，08:00 · 输入 25 · 输出 0 · 缓存 暂无数据 · 合计（已知项） 25"/,
  )
  assert.match(result, /<rect [^>]*width="48"[^>]*fill="blue"/)
  assert.equal([...result.matchAll(/<rect /g)].length, 1)
  assert.doesNotMatch(result, /type="range"|<path/)
  const zeros = renderSeries(['08:00'], [series[1]!], 'stacked-bar')
  assert.match(zeros, /输出 0 · 合计 0/)
  assert.doesNotMatch(zeros, /<rect /)
})
