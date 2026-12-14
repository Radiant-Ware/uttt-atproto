// R3's acceptance run, without a browser: two real accounts play a match through the
// deployed actor, then each publishes the result receipt the browser would publish —
// served by the same endpoints, signed into the same repositories, resolved through the
// same lexicon.
//
//   node client/scripts/receipt.mjs <X app password> <O app password> [appview] [engine]
//
// The app passwords are used only to mint a session and a service token, which is what a
// browser does with OAuth; the write path below is the browser's, not a shortcut around it.
import { readFileSync } from 'node:fs'
import { createClient } from 'rivetkit/client'

const env = Object.fromEntries(
  readFileSync(new URL('../../secrets/pds-test-accounts.env', import.meta.url), 'utf8')
    .split('\n')
    .filter((l) => l.includes('=') && !l.trim().startsWith('#'))
    .map((l) => [l.slice(0, l.indexOf('=')).trim(), l.slice(l.indexOf('=') + 1).trim()]),
)

// --forge writes O's receipt wrong on purpose: the two then disagree, and the service must
// believe neither. It is the negative half of the acceptance run.
const forge = process.argv.includes('--forge')
const [xPassword, oPassword, appviewArg, engineArg] = process.argv.slice(2).filter((a) => !a.startsWith('--'))
const PDS = env.PDS ?? 'https://pds.wickd.xyz'
const APPVIEW = appviewArg ?? 'https://uttt.wickd.xyz'
const AUD = 'did:web:uttt.wickd.xyz#uttt_game'
const LXM = 'net.radiantware.uttt.match'
const COLLECTION = 'net.radiantware.uttt.result'

const players = {
  x: { handle: env.THING_X_HANDLE, password: xPassword ?? env.THING_X_APP_PASSWORD },
  o: { handle: env.THING_O_HANDLE, password: oPassword ?? env.THING_O_APP_PASSWORD },
}
if (!players.x.password || !players.o.password) {
  console.error('usage: receipt.mjs <X app password> <O app password> [appview] [engine]')
  process.exit(2)
}

async function json(url, init) {
  const res = await fetch(url, init)
  const body = await res.json().catch(() => ({}))
  if (!res.ok) throw new Error(`${url} -> ${res.status} ${JSON.stringify(body)}`)
  return body
}

async function session(who) {
  const out = await json(`${PDS}/xrpc/com.atproto.server.createSession`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ identifier: who.handle, password: who.password }),
  })
  const auth = await json(
    `${PDS}/xrpc/com.atproto.server.getServiceAuth?aud=${encodeURIComponent(AUD)}&lxm=${encodeURIComponent(LXM)}`,
    { headers: { Authorization: `Bearer ${out.accessJwt}` } },
  )
  return { did: out.did, accessJwt: out.accessJwt, serviceToken: auth.token }
}

const x = await session(players.x)
const o = await session(players.o)
console.log('players:', x.did, o.did)

const engine = await json(`${APPVIEW}/api/rivet-token`, { method: 'POST' })
console.log('engine token:', engine.token ? `${engine.token.length} chars` : 'MISSING')
const client = createClient({ endpoint: engineArg ?? 'https://rivet.wickd.xyz', token: engine.token })

const queueKey = ['queue', `receipt-${Date.now()}`]
const waiting = client.queue.getOrCreate(queueKey, { params: { token: o.serviceToken } }).connect()
const matched = new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('no matched event within 10s')), 10000)
  waiting.on('matched', (e) => {
    clearTimeout(timer)
    resolve(e)
  })
})
await client.queue.getOrCreate(queueKey, { params: { token: x.serviceToken } }).connect()
  .action({ name: 'enqueue', args: [] })
const second = await waiting.action({ name: 'enqueue', args: [] })
const event = await matched
console.log('matched:', event.match_id, '| x:', event.x === x.did, '| o:', event.o === o.did)
if (event.match_id !== second.match_id) throw new Error('the two players were given different matches')

const open = (who) => client.match
  .getOrCreate(['match', event.match_id], { params: { token: who.serviceToken }, createWithInput: { match_id: event.match_id, x: event.x, o: event.o } })
  .connect()
const mx = open(x)
const mo = open(o)
const xv = await mx.action({ name: 'join', args: [] })
const ov = await mo.action({ name: 'join', args: [] })
console.log('roles:', xv.you, ov.you, '| transcript before a move:', xv.transcript.slice(0, 12))

const opened = await mx.action({ name: 'move', args: [{ board: 4, cell: 4 }] })
if (!opened.played) throw new Error(`X could not open: ${opened.reason}`)
const reply = await mo.action({ name: 'move', args: [{ board: 4, cell: 0 }] })
if (!reply.played) throw new Error(`O could not reply: ${reply.reason}`)

// End it the way a player would, so the receipt has a result to name.
const resigned = await mx.action({ name: 'resign', args: [] })
const final = resigned.snapshot
console.log('final:', final.result, '| moves', final.moves, '| transcript', final.transcript)
if (final.result === 'ongoing') throw new Error('the match did not end')
if (!/^[0-9a-f]{64}$/.test(final.transcript)) throw new Error('the actor did not hand out a fingerprint')
if (!final.receipt) throw new Error('the actor did not sign the receipt — is UTTT_RECEIPT_KEY set?')
console.log('receipt signature:', final.receipt.slice(0, 16) + '…')

const write = (who, role, opponent, snapshot, lie = false) => json(`${PDS}/xrpc/com.atproto.repo.putRecord`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${who.accessJwt}` },
  body: JSON.stringify({
    repo: who.did,
    collection: COLLECTION,
    rkey: event.match_id,
    record: {
      $type: COLLECTION,
      match: event.match_id,
      opponent,
      role,
      outcome: lie ? (snapshot.result === 'xWins' ? 'oWins' : 'xWins') : snapshot.result,
      moves: snapshot.moves,
      transcript: lie ? snapshot.transcript.replace(/^./, (c) => (c === '0' ? '1' : '0')) : snapshot.transcript,
      endedAt: new Date().toISOString(),
      // The actor's signature is the evidence; without it the service rates nothing.
      ...(snapshot.receipt ? { signature: snapshot.receipt } : {}),
    },
  }),
})

const xr = await write(x, 'X', o.did, final)
const or = await write(o, 'O', x.did, final, forge)
if (forge) console.log('forged O receipt: outcome and transcript corrupted on purpose')
console.log('wrote X receipt:', xr.uri, xr.cid.slice(0, 12))
console.log('wrote O receipt:', or.uri, or.cid.slice(0, 12))
console.log('MATCH_ID=' + event.match_id)
