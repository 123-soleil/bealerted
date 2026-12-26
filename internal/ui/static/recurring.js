import { field, h, zone } from './lib.js'

const days = [['1', 'Monday'], ['2', 'Tuesday'], ['3', 'Wednesday'], ['4', 'Thursday'], ['5', 'Friday'], ['6', 'Saturday'], ['0', 'Sunday']]
const two = n => String(n).padStart(2, '0')

// readSchedule finds the simple schedules in a cron expression.
function readSchedule(text) {
  const [, minute, hour, day, month, weekday] = /^\s*(\d+)\s+(\d+)\s+(\*|\d+)\s+(\*)\s+(\*|[0-7](?:,[0-7])*)\s*$/.exec(text) ?? []
  if (!month || day !== '*' && weekday !== '*') return { repeat: 'cron' }
  const at = `${two(hour)}:${two(minute)}`
  if (day !== '*') return { repeat: 'month', at, day }
  return { repeat: 'week', at, weekdays: weekday === '*' ? days.map(([n]) => n) : weekday.split(',').map(n => String(n % 7)) }
}

// describe tells when a silence comes back.
export function describe({ schedule, timeZone, duration }) {
  const { repeat, at, day, weekdays } = readSchedule(schedule), rest = `for ${duration} (${timeZone})`
  if (repeat === 'cron') return `${schedule}, ${rest}`
  if (repeat === 'month') return `On day ${day} of every month at ${at}, ${rest}`
  const names = days.filter(([n]) => weekdays.includes(n)).map(([, name]) => name)
  return `Every ${names.length === 7 ? 'day' : names.join(', ')} at ${at}, ${rest}`
}

// repetition returns the fields that tell when a silence comes back, for its form.
export function repetition({ schedule = '0 2 * * 0', timeZone = zone(), duration = '2h' }) {
  const simple = readSchedule(schedule)
  const input = (value, props) => h('input', { value, required: true, autocomplete: 'off', spellcheck: 'false', ...props })
  const at = input(simple.at ?? '02:00', { type: 'time' })
  const day = input(simple.day ?? '1', { type: 'number', min: 1, max: 31 })
  const cron = input(schedule)
  const length = input(duration, { placeholder: '2h' })
  const area = input(timeZone, { list: 'time-zones' })
  const boxes = days.map(([n, name]) => [n, h('input', { type: 'checkbox', checked: (simple.weekdays ?? ['0']).includes(n) }), name])
  const week = h('fieldset', {}, h('legend', {}, 'Days'), h('div', { class: 'targets' }, boxes.map(([, box, name]) => h('label', {}, box, name))))
  const parts = { at: field('Start', at), day: field('Day of the month', day), cron: field('Cron expression', cron) }
  const repeat = h('select', { value: simple.repeat, onchange: () => show() }, [['week', 'Every week'], ['month', 'Every month'], ['cron', 'Cron expression']].map(([key, text]) => h('option', { value: key }, text)))
  function show() {
    const kind = repeat.value
    week.hidden = kind !== 'week'
    parts.at.hidden = kind === 'cron'
    parts.day.hidden = kind !== 'month'
    parts.cron.hidden = kind !== 'cron'
    for (const part of Object.values(parts)) part.querySelector('input').disabled = part.hidden // Otherwise, a hidden field could refuse the form.
  }
  show()
  return {
    fields: [
      h('div', { class: 'row' }, field('Repeat', repeat), parts.day, parts.cron, parts.at, field('Duration', length)),
      week,
      field('Time zone', area), h('datalist', { id: 'time-zones' }, (Intl.supportedValuesOf?.('timeZone') ?? []).map(name => h('option', { value: name }))),
    ],
    read() {
      const [hour, minute] = at.value.split(':').map(Number)
      const chosen = boxes.filter(([, box]) => box.checked).map(([n]) => n)
      if (repeat.value === 'week' && !chosen.length) throw new Error('Choose at least one day')
      return {
        schedule: repeat.value === 'cron' ? cron.value : repeat.value === 'month' ? `${minute} ${hour} ${day.value} * *` : `${minute} ${hour} * * ${chosen.length === 7 ? '*' : chosen.join(',')}`,
        timeZone: area.value.trim(), duration: length.value.trim().replaceAll(' ', ''),
      }
    },
  }
}
