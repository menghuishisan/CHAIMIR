const DAY_PATTERN = /^(?!0000)\d{4}-\d{2}-\d{2}$/
const DAY_MS = 86_400_000

/** UTC 只用于表示日历日期；该值不是用户所在地的午夜。 */
export function parseDateInput(raw: string): Date | undefined {
  const value = raw.trim()
  if (!DAY_PATTERN.test(value)) return undefined
  const date = new Date(value)
  if (Number.isFinite(date.getTime()) && date.toISOString().startsWith(`${value}T`)) return date
}

function calendarDayTime(date: Date, offset = 0): number {
  return new Date(0).setUTCFullYear(date.getFullYear(), date.getMonth(), date.getDate() + offset)
}

/** 按本地日期跨过的日历天数，不受日长变化影响。 */
export function calendarDayDiff(from: Date, to: Date): number {
  return (calendarDayTime(to) - calendarDayTime(from)) / DAY_MS
}

export function toDateInputValue(value: string | Date | undefined, offset = 0): string {
  if (value === undefined) return ''
  const day = new Date(calendarDayTime(typeof value === 'string' ? new Date(value) : value, offset))
  if (!Number.isFinite(day.getTime())) return ''
  const isoDay = day.toISOString().slice(0, 10)
  return DAY_PATTERN.test(isoDay) ? isoDay : ''
}

export function toDateTimeInputValue(value: string | undefined): string {
  if (!value) return ''
  const date = new Date(value)
  const day = toDateInputValue(date)
  if (!day) return ''
  const pad = (number: number) => String(number).padStart(2, '0')
  return `${day}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

/** 本地闭区间；整日被时区跳过时，不能把它转换成另一天。 */
export function localDateInputRange(raw: string) {
  const day = parseDateInput(raw)
  if (!day) return undefined
  const date = raw.trim()
  const start = new Date(`${date}T00:00:00`)
  if (toDateInputValue(start) !== date) return undefined
  const tomorrow = new Date(day.getTime() + DAY_MS).toISOString().split('T', 1)[0]
  const nextStart = Date.parse(`${tomorrow}T00:00:00`)
  return { date, start: start.toISOString(), end: new Date(nextStart - 1).toISOString() }
}
