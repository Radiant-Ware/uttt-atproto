// One headless opponent: enqueue, wait for a match, join it, and report what it sees.
//   node client/scripts/opponent.mjs <token> [endpoint] [engine-token]
import { createClient } from 'rivetkit/client'

const [, , token, endpoint = 'http://127.0.0.1:6420', engineToken = 'default'] = process.argv
if (!token) {
  console.error('usage: opponent.mjs <token> [endpoint] [engine-token]')
  process.exit(2)
}
const client = createClient({ endpoint, token: engineToken })
const queue = client.queue.getOrCreate(['queue', 'main'], { params: { token } }).connect()

const matched = new Promise((resolve, reject) => {
  setTimeout(() => reject(new Error('no matched event within 30s')), 30000)
  queue.on('matched', resolve)
})
const queued = await queue.action({ name: 'enqueue', args: [] })
console.log('queued:', JSON.stringify(queued))
const event = await matched
console.log('matched:', JSON.stringify(event))

const match = client.match
  .getOrCreate(['match', event.match_id], { params: { token }, createWithInput: { x: event.x, o: event.o } })
  .connect()
match.on('state', (state) => console.log('state:', JSON.stringify(state)))
const joined = await match.action({ name: 'join', args: [] })
console.log('joined:', JSON.stringify(joined))
setTimeout(() => process.exit(0), 20000)
