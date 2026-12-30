import { DurableObject } from 'cloudflare:workers'
import { EmailMessage } from 'cloudflare:email'
import { alertMail, authorized, beat, checkSilence, mime } from './lib.mjs'

async function send(env, mail) {
  await env.MAIL.send(new EmailMessage(env.FROM, env.TO, mime(env.FROM, env.TO, mail, new Date())))
  console.log(`sent: ${mail.subject}`)
}

/** One per source. Its alarm goes off when the source has been silent for too long. */
export class Heartbeat extends DurableObject {
  beat(source) {
    return beat(this.ctx.storage, source, Date.now(), (mail) => send(this.env, mail))
  }

  alarm() {
    return checkSilence(this.ctx.storage, Date.now(), (mail) => send(this.env, mail))
  }
}

export default {
  /** An error becomes a 500, and Alertmanager tries again. */
  async fetch(request, env) {
    // Whoever checks from outside can only say that all is well.
    const routes = {
      '/alerts': [env.MONITORING_KEY, async () => send(env, alertMail(await request.json()))],
      '/heartbeat/monitoring': [env.MONITORING_KEY, () => env.HEARTBEAT.getByName('monitoring').beat('monitoring')],
      '/heartbeat/outside': [env.OUTSIDE_KEY, () => env.HEARTBEAT.getByName('outside').beat('outside')],
    }
    const [key, handle] = routes[new URL(request.url).pathname] ?? []
    if (request.method !== 'POST' || !authorized(request.headers.get('Authorization'), key)) {
      return new Response('Not found\n', { status: 404 })
    }
    await handle()
    return new Response(null, { status: 204 })
  },
}
