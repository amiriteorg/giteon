// Everything that needs no Cloudflare module, so that Node can test it.
import { timingSafeEqual } from 'node:crypto'

const MINUTE = 60_000
/** The monitoring and the outside check both report every five minutes. */
export const SILENT_AFTER = 15 * MINUTE
export const REMIND_AFTER = 24 * 60 * MINUTE
export const RETRY_AFTER = 5 * MINUTE
const MOST_ALERTS = 20

const RUNBOOK = 'https://github.com/amiriteorg/giteon/blob/main/docs/runbooks/alerts.md'

const SOURCES = {
  monitoring: {
    silent: 'The monitoring is silent',
    why: 'The server is down or cut off, its monitoring is broken, or an alert could not be delivered.',
  },
  outside: {
    silent: 'The check from outside fails',
    why: 'Giteon can\'t be reached from another network, or the machine that checks is down.',
  },
}

/** Without a key of at least 32 characters, nobody is authorized. */
export function authorized(header, key) {
  if (!key || key.length < 32) return false
  const got = Buffer.from(header ?? '')
  const want = Buffer.from(`Bearer ${key}`)
  return got.length === want.length && timingSafeEqual(got, want)
}

const time = (ms) => `${new Date(ms).toISOString().slice(0, 16).replace('T', ' ')} UTC`

/** What Alertmanager's webhook sends, as an email. */
export function alertMail({ status, alerts }) {
  const name = alerts[0]?.labels.alertname ?? 'Alert'
  const resolved = status === 'resolved'
  const lines = alerts.slice(0, MOST_ALERTS).flatMap(({ status, labels, annotations, startsAt, endsAt }) => {
    const { alertname, severity, ...rest } = labels
    const details = Object.entries(rest).map(([label, value]) => `${label}=${value}`)
    return [
      `${status === 'resolved' ? 'Resolved' : severity ?? 'alert'}: ${annotations?.summary ?? alertname}`,
      ...(details.length > 0 ? [`  ${details.join(', ')}`] : []),
      `  since ${time(Date.parse(startsAt))}${status === 'resolved' ? `, until ${time(Date.parse(endsAt))}` : ''}`,
      '',
    ]
  })
  if (alerts.length > MOST_ALERTS) lines.push(`${alerts.length - MOST_ALERTS} more are not listed.`, '')
  return { subject: `Giteon: ${name}${resolved ? ' is resolved' : ''}`, text: [...lines, `What to do: ${RUNBOOK}`].join('\n') }
}

/** Notes a sign of life, and says so if its absence was reported. */
export async function beat(storage, source, now, send) {
  const { silentSince } = (await storage.get('state')) ?? {}
  await storage.put('state', { source, last: now, silentSince })
  await storage.setAlarm(now + SILENT_AFTER)
  if (silentSince === undefined) return
  await send({
    subject: `Giteon: ${SOURCES[source].silent}: resolved`,
    text: `It reports again since ${time(now)}. The last report before that was at ${time(silentSince)}.`,
  })
  await storage.put('state', { source, last: now })
}

/** Runs when no sign of life has come for a while. The first one ever starts the clock. */
export async function checkSilence(storage, now, send) {
  const { source, last } = await storage.get('state')
  if (now < last + SILENT_AFTER) return storage.setAlarm(last + SILENT_AFTER)
  await storage.put('state', { source, last, silentSince: last })
  let next = REMIND_AFTER
  try {
    await send({
      subject: `Giteon: ${SOURCES[source].silent}`,
      text: [
        `The last report came at ${time(last)}. ${SOURCES[source].why}`,
        '',
        'You get this once a day until it reports again.',
        '',
        `What to do: ${RUNBOOK}`,
      ].join('\n'),
    })
  } catch (error) {
    console.error(`could not send: ${error}`)
    next = RETRY_AFTER
  }
  // A sign of life that came while the email was being sent has set its own.
  if ((await storage.getAlarm()) === null) await storage.setAlarm(now + next)
}

/** A plain-text message. Nothing in an alert can add a header or a second recipient. */
export function mime(from, to, { subject, text }, now) {
  return [
    `From: Giteon <${from}>`,
    `To: <${to}>`,
    `Subject: ${subject.replace(/[^\x20-\x7e]/g, '?').slice(0, 100)}`,
    `Date: ${now.toUTCString().replace('GMT', '+0000')}`,
    `Message-ID: <${crypto.randomUUID()}@${from.split('@')[1]}>`,
    'MIME-Version: 1.0',
    'Content-Type: text/plain; charset=utf-8',
    'Content-Transfer-Encoding: base64',
    '',
    Buffer.from(text).toString('base64').replace(/.{76}/g, '$&\r\n'),
    '',
  ].join('\r\n')
}
