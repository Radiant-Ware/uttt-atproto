import { createClient } from 'rivetkit/client'
const [, , token, endpoint, engineToken, board, cell] = process.argv
const client = createClient({ endpoint, token: engineToken })
const queue = client.queue.getOrCreate(['queue', 'main'], { params: { token } }).connect()
const matched = new Promise((resolve) => queue.on('matched', resolve))
await queue.action({ name: 'enqueue', args: [] })
const event = await matched
const match = client.match
  .getOrCreate(['match', event.match_id], { params: { token }, createWithInput: { x: event.x, o: event.o } })
  .connect()
await match.action({ name: 'join', args: [] })
const res = await match.action({ name: 'move', args: [{ board: Number(board), cell: Number(cell) }] })
console.log('moved:', res.played, res.reason ?? '')
setTimeout(() => process.exit(0), 15000)
