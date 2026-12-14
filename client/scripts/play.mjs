// A headless pair of players using the same JS client the browser uses. It proves the wire
// path — queue, matched event, match connection, move, state event — without a browser.
//
//   node client/scripts/play.mjs <x-token> <o-token> [endpoint] [engine-token]
import { createClient } from 'rivetkit/client'

const [, , xToken, oToken, endpoint = 'http://127.0.0.1:6420', engineToken = 'default'] = process.argv
if (!xToken || !oToken) {
  console.error('usage: play.mjs <x-token> <o-token> [endpoint] [engine-token]')
  process.exit(2)
}

const client = createClient({ endpoint, token: engineToken })
const queueKey = ['queue', `smoke-${Date.now()}`]
const find = (token) => client.queue.getOrCreate(queueKey, { params: { token } }).connect()

const x = find(xToken)
const o = find(oToken)

const matched = new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('no matched event within 10s')), 10000)
  o.on('matched', (event) => {
    clearTimeout(timer)
    resolve(event)
  })
})

const first = await x.action({ name: 'enqueue', args: [] })
console.log('first enqueued:', JSON.stringify(first))
const second = await o.action({ name: 'enqueue', args: [] })
console.log('second enqueued:', JSON.stringify(second))
const event = await matched
console.log('matched event on the waiting player:', JSON.stringify(event))
if (event.match_id !== second.match_id) throw new Error('the two players were given different matches')

const openMatch = (token) =>
  client.match
    .getOrCreate(['match', event.match_id], {
      params: { token },
      createWithInput: { match_id: event.match_id, x: event.x, o: event.o },
    })
    .connect()

const mx = openMatch(xToken)
const mo = openMatch(oToken)

const heard = new Promise((resolve, reject) => {
  const timer = setTimeout(() => reject(new Error('no state event within 10s')), 10000)
  mo.on('state', (state) => {
    if (state.moves >= 1) {
      clearTimeout(timer)
      resolve(state)
    }
  })
})

const xv = await mx.action({ name: 'join', args: [] })
const ov = await mo.action({ name: 'join', args: [] })
console.log('X sees', xv.you, 'O sees', ov.you, '| turn', xv.turn)
if (xv.you !== 'X' || ov.you !== 'O') throw new Error('roles are wrong')

const refused = await mo.action({ name: 'move', args: [{ board: 0, cell: 0 }] })
console.log('O moving first:', refused.played ? 'ACCEPTED (wrong)' : refused.reason)
if (refused.played) throw new Error('O was allowed to move first')

const opened = await mx.action({ name: 'move', args: [{ board: 4, cell: 4 }] })
console.log('X opens:', opened.played, '| moves', opened.snapshot.moves, '| turn', opened.snapshot.turn)
if (!opened.played) throw new Error(`X could not open: ${opened.reason}`)

const state = await heard
console.log('O heard the move:', state.moves, 'moves, turn', state.turn)
if (state.turn !== 'O') throw new Error('O was not told it is their turn')

const reply = await mo.action({ name: 'move', args: [{ board: 4, cell: 0 }] })
console.log('O replies:', reply.played, '| moves', reply.snapshot.moves)
if (!reply.played) throw new Error(`O could not reply: ${reply.reason}`)

console.log('cells:', reply.snapshot.cells)
console.log('ok')
process.exit(0)
