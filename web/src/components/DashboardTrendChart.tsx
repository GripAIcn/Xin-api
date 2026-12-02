import TrendChart from '@/components/TrendChart'

export interface TrendDatum {
  label: string
  value: number
  title: string
}

interface DashboardTrendChartProps {
  data: TrendDatum[]
  color: string
  formatValue: (value: number) => string
  ariaLabel: string
}

export default function DashboardTrendChart({
  data,
  color,
  formatValue,
  ariaLabel,
}: DashboardTrendChartProps) {
  const points = data.map(({ label, value, title }) => ({ label, title, values: [value] }))
  return <TrendChart points={points} colors={[color]} formatValue={formatValue} label={ariaLabel} />
}
