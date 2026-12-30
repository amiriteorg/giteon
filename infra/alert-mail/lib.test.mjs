import assert from 'node:assert/strict'
import { test } from 'node:test'
import { alertMail, authorized, beat, checkSilence, mime, REMIND_AFTER, RETRY_AFTER, SILENT_AFTER } from './lib.mjs'

const T0 = Date.parse('2026-12-30T12:00:00Z')
const MINUTE = 60_000

test('only the right key is accepted', () => {
  const key = 'k'.repeat(32)
  assert.equal(authorized(`Bearer ${key}`, key), true)
  for (const header of [null, '', key, 'Bearer ', `Bearer ${key}x`, `Bearer ${'x'.repeat(32)}`]) {
    assert.equal(authorized(header, key), false, header)
  }
  for (const missing of [undefined, '', 'short']) assert.equal(authorized(`Bearer ${missing ?? ''}`, missing), false)
})

const alert = (status, labels, summary) => ({
  status, labels, annotations: { summary }, startsAt: '2026-12-30T12:00:00.123Z',
  endsAt: status === 'resolved' ? '2026-12-30T12:30:00Z' : '0001-01-01T00:00:00Z',
})

test('an alert becomes an email', () => {
  const mail = alertMail({ status: 'firing', alerts: [
    alert('firing', { alertname: 'ServiceDown', severity: 'critical', probe: 'forge' }, 'forge does not answer'),
    alert('resolved', { alertname: 'ServiceDown', severity: 'critical', probe: 'giteond' }, 'giteond does not answer'),
  ] })
  assert.equal(mail.subject, 'Giteon: ServiceDown')
  assert.match(mail.text, /^critical: forge does not answer\n  probe=forge\n  since 2026-12-30 12:00 UTC\n/)
  assert.match(mail.text, /\nResolved: giteond does not answer\n  probe=giteond\n  since 2026-12-30 12:00 UTC, until 2026-12-30 12:30 UTC\n/)
  assert.equal(alertMail({ status: 'resolved', alerts: [alert('resolved', { alertname: 'DiskFilling' })] }).subject, 'Giteon: DiskFilling is resolved')
})

test('a long list is cut and says so', () => {
  const alerts = Array.from({ length: 25 }, (_, i) => alert('firing', { alertname: 'A', n: `${i}` }, `number ${i}.`))
  const { text } = alertMail({ status: 'firing', alerts })
  assert.match(text, /number 19\./)
  assert.doesNotMatch(text, /number 20\./)
  assert.match(text, /5 more are not listed/)
})

test('an alert can add neither a header nor a line to the message', () => {
  const text = `Größe\r\nBcc: x@example.org\r\n${'long '.repeat(100)}`
  const message = mime('a@example.org', 'b@example.org', { subject: 'x\r\nBcc: x@example.org\r\n\r\nü', text }, new Date(T0))
  const [head, body] = message.split('\r\n\r\n')
  assert.deepEqual(head.split('\r\n').map((line) => line.split(':')[0]), ['From', 'To', 'Subject', 'Date', 'Message-ID',
    'MIME-Version', 'Content-Type', 'Content-Transfer-Encoding'])
  assert.match(head, /\r\nDate: Wed, 30 Dec 2026 12:00:00 \+0000\r\n/)
  assert.ok(body.split('\r\n').every((line) => line.length <= 76))
  assert.equal(Buffer.from(body, 'base64').toString(), text)
})

/** A storage with one alarm, and a clock that runs the alarm when it is due. */
function world() {
  const w = { now: T0, state: undefined, due: null, mails: [], broken: false, duringSend: undefined }
  const storage = {
    get: async () => structuredClone(w.state),
    put: async (_, state) => { w.state = state },
    getAlarm: async () => w.due,
    setAlarm: async (due) => { w.due = due },
  }
  const send = async ({ subject }) => {
    await w.duringSend?.()
    if (w.broken) throw new Error('no mail today')
    w.mails.push(`${(w.now - T0) / MINUTE} ${subject}`)
  }
  w.beat = () => beat(storage, 'outside', w.now, send)
  w.wait = async (time) => {
    for (const end = w.now + time; ; ) {
      if (w.due === null || w.due > end) { w.now = end; return }
      w.now = w.due
      w.due = null
      await checkSilence(storage, w.now, send)
    }
  }
  return w
}

test('regular signs of life raise nothing', async () => {
  const w = world()
  for (let i = 0; i < 100; i++) { await w.beat(); await w.wait(SILENT_AFTER - 1) }
  assert.deepEqual(w.mails, [])
})

test('silence is reported once a day, and so is its end', async () => {
  const w = world()
  await w.beat()
  await w.wait(2 * REMIND_AFTER)
  await w.beat()
  await w.wait(SILENT_AFTER - 1)
  await w.beat()
  assert.deepEqual(w.mails, ['15 Giteon: The check from outside fails', '1455 Giteon: The check from outside fails',
    '2880 Giteon: The check from outside fails: resolved'])
})

test('an email that could not be sent is tried again', async (t) => {
  t.mock.method(console, 'error', () => {})
  const w = world()
  await w.beat()
  w.broken = true
  await w.wait(SILENT_AFTER + 2 * RETRY_AFTER - 1)
  assert.deepEqual(w.mails, [])
  w.broken = false
  await w.wait(1)
  assert.deepEqual(w.mails, ['25 Giteon: The check from outside fails'])
  // The same for the end of the silence.
  w.broken = true
  await assert.rejects(w.beat(), /no mail today/)
  w.broken = false
  await w.wait(5 * MINUTE)
  await w.beat()
  assert.equal(w.mails[1], '30 Giteon: The check from outside fails: resolved')
})

test('a sign of life while the email is being sent keeps its own alarm', async () => {
  const w = world()
  await w.beat()
  w.duringSend = () => { w.duringSend = undefined; return w.beat() }
  await w.wait(SILENT_AFTER)
  assert.equal(w.due, w.now + SILENT_AFTER)
  assert.equal(w.state.silentSince, undefined)
})
