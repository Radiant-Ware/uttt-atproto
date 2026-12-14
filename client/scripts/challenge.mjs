// The direct-challenge path, end to end: one account challenges another, the other sees the
// invitation without having been online when it was sent, accepts it, and both play a move.
//
//   node client/scripts/challenge.mjs
import { readFileSync } from 'node:fs'
import { createClient } from 'rivetkit/client'

const env = Object.fromEntries(
  readFileSync(new URL('../../secrets/pds-test-accounts.env', import.meta.url), 'utf8')
    .split('\n')
    .filter((l) => l.includes('=') && !l.trim().startsWith('#'))
    .map((l) => [l.slice(0, l.indexOf('=')).trim(), l.slice(l.indexOf('=') + 1).trim()]),
)
const AUD = 'did:web:uttt.wickd.xyz#uttt_game'
const LXM = 'net.radiantware.uttt.match'
const APPVIEW = 'https://uttt.wickd.xyz'
const ENGINE = 'https://rivet.wickd.xyz'

async function json(url, init) {
  const res = await fetch(url, init)
  const body = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(`${url} -> ${res.status} ${JSON.stringify(body)}`)
  return body
}

async function session(handle, password) {
  const s = await json(`${env.PDS}/xrpc/com.atproto.server.createSession`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ identifier: handle, password }),
  })
  const auth = await json(
    `${env.PDS}/xrpc/com.atproto.server.getServiceAuth?aud=${encodeURIComponent(AUD)}&lxm=${encodeURIComponent(LXM)}`,
    { headers: { Authorization: `Bearer ${s.accessJwt}` } },
  )
  return { did: s.did, token: auth.token }
}

const x = await session(env.THING_X_HANDLE, env.THING_X_APP_PASSWORD)
const o = await session(env.THING_O_HANDLE, env.THING_O_APP_PASSWORD)
const engine = await json(`${APPVIEW}/api/rivet-token`, { method: 'POST' })
const client = createClient({ endpoint: ENGINE, token: engine.token })

// A queue of its own, so this run cannot be paired with anyone else.
const key = ['queue', `challenge-${Date.now()}`]
const open = (who) => client.queue.getOrCreate(key, { params: { token: who.token } }).connect()
const qx = open(x)
const qo = open(o)

// O is not in the queue and not connected as a player; the invitation has to wait for them.
const sent = await qx.action({ name: 'challenge', args: [{ to: o.did }] })
console.log('challenge sent:', JSON.stringify(sent))
if (!sent.waiting) throw new Error('the challenge did not wait for an answer')

const pending = await qo.action({ name: 'pending', args: [] })
console.log('O sees:', JSON.stringify(pending))
if (pending.length !== 1 || pending[0].from !== x.did) throw new Error('O did not see the invitation')

// The challenger asks whether it has been answered — this is the path that survives a reload
// or a sleeping actor, where the event would be missed.
const before = await qx.action({ name: 'status', args: [{ id: sent.id }] })
console.log('status before:', JSON.stringify(before))
if (!before.open || before.match_id) throw new Error('an unanswered challenge should be open')

const heard = new Promise((resolve) => qx.on('matched', resolve))
const accepted = await qo.action({ name: 'accept', args: [{ id: pending[0].id }] })
console.log('accepted:', JSON.stringify(accepted))
if (!accepted.match_id) throw new Error('accepting did not produce a match')

const answered = await qx.action({ name: 'status', args: [{ id: sent.id }] })
console.log('status after:', JSON.stringify(answered))
if (answered.match_id !== accepted.match_id) throw new Error('the challenger cannot see the answer')
if (answered.open) throw new Error('an answered challenge still reports itself open')

const announced = await heard
if (announced.match_id !== accepted.match_id) throw new Error('the two players were told different matches')
console.log('challenger heard:', announced.match_id, 'as', announced.role)

const openMatch = (who) => client.match
  .getOrCreate(['match', accepted.match_id], {
    params: { token: who.token },
    createWithInput: { match_id: accepted.match_id, x: announced.x, o: announced.o },
  })
  .connect()
const mx = openMatch(x)
const mo = openMatch(o)
const xv = await mx.action({ name: 'join', args: [] })
const ov = await mo.action({ name: 'join', args: [] })
console.log('roles:', xv.you, ov.you)
if (xv.you === ov.you) throw new Error('both players were given the same mark')

const opener = xv.you === 'X' ? mx : mo
const played = await opener.action({ name: 'move', args: [{ board: 4, cell: 4 }] })
if (!played.played) throw new Error(`the first move was refused: ${played.reason}`)
console.log('first move played, moves =', played.snapshot.moves)

const after = await qo.action({ name: 'pending', args: [] })
if (after.length !== 0) throw new Error('an answered invitation is still listed')
console.log('ok')
process.exit(0)
