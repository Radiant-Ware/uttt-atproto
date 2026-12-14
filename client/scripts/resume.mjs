// Does a match survive the node that was holding it? Two phases, so a restart can happen
// between them:
//
//   node client/scripts/resume.mjs start     # queues, plays two moves, prints the match id
//   docker restart uttt-node                 # the actor's process is gone
//   node client/scripts/resume.mjs join <id> # both players rejoin and read the position
//
// With object storage configured, the actor's state comes back from the bucket; with the
// local volume it comes back from disk. Either way the moves must still be there, which is
// the whole claim of "state is off the box".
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

const [mode, matchArg] = process.argv.slice(2)
if (mode !== 'start' && mode !== 'join') {
  console.error('usage: resume.mjs start | join <match id>')
  process.exit(2)
}
const x = await session(env.THING_X_HANDLE, env.THING_X_APP_PASSWORD)
const o = await session(env.THING_O_HANDLE, env.THING_O_APP_PASSWORD)
const engine = await json(`${APPVIEW}/api/rivet-token`, { method: 'POST' })
const client = createClient({ endpoint: ENGINE, token: engine.token })

if (mode === 'start') {
  const q = ['queue', `resume-${Date.now()}`]
  const waiting = client.queue.getOrCreate(q, { params: { token: o.token } }).connect()
  const matched = new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('no matched event within 15s')), 15000)
    waiting.on('matched', (e) => {
      clearTimeout(timer)
      resolve(e)
    })
  })
  await client.queue.getOrCreate(q, { params: { token: x.token } }).connect()
    .action({ name: 'enqueue', args: [] })
  const second = await waiting.action({ name: 'enqueue', args: [] })
  const event = await matched
  if (event.match_id !== second.match_id) throw new Error('the two players were given different matches')
  const open = (token) => client.match
    .getOrCreate(['match', event.match_id], {
      params: { token },
      createWithInput: { match_id: event.match_id, x: event.x, o: event.o },
    })
    .connect()
  const mx = open(x.token)
  const mo = open(o.token)
  await mx.action({ name: 'join', args: [] })
  await mo.action({ name: 'join', args: [] })
  const a = await mx.action({ name: 'move', args: [{ board: 4, cell: 4 }] })
  const b = await mo.action({ name: 'move', args: [{ board: 4, cell: 0 }] })
  if (!a.played || !b.played) throw new Error(`moves refused: ${a.reason ?? ''} ${b.reason ?? ''}`)
  console.log('PLAYED', event.match_id, 'moves=' + b.snapshot.moves)
  process.exit(0)
}

const mx = client.match.getOrCreate(['match', matchArg], { params: { token: x.token } }).connect()
const snap = await mx.action({ name: 'join', args: [] })
console.log('REJOINED', matchArg, 'moves=' + snap.moves, 'turn=' + snap.turn,
  'cells=' + snap.cells.slice(0, 12))
process.exit(0)
