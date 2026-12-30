import { it } from 'node:test'
import assert from 'node:assert/strict'
import { planBulkAdd, saveBulkConnections, splitBulkPlan } from './bulk-add'

it('saves 535 entries in six ordered writes with accurate partial results', async () => {
  const plan = planBulkAdd(Array.from({length:535}, (_,i)=>`synthetic-${i}`))
  const sizes: number[] = []
  const progress: number[] = []
  const result = await saveBulkConnections(plan, 'example', false, async batch => {
    sizes.push(batch.length)
    assert.ok(batch.every(p => p.testStatus === 'unknown' && p.authType === 'apikey' && p.priority === undefined))
    return {results:batch.map(p => ({success:p.name !== 'Key 244'}))}
  }, n => progress.push(n))
  assert.deepEqual(sizes,[100,100,100,100,100,35])
  assert.deepEqual(progress,[100,200,300,400,500,535])
  assert.deepEqual(result,{success:534,failed:1,unconfirmed:0,notSent:0})
})

it('stops on an uncertain response without replaying writes or misreporting results', async () => {
  for (const mode of ['network','malformed']) {
    let calls = 0
    const plan = planBulkAdd(Array.from({length:250}, (_,i)=>`synthetic-${i}`))
    const result = await saveBulkConnections(plan, 'example', false, async batch => {
      if (++calls === 1) return {results:batch.map(() => ({success:true}))}
      if (mode === 'network') throw Error('disconnected')
      return {results:[]}
    }, () => {})
    assert.equal(calls,2)
    assert.deepEqual(result,{success:100,failed:0,unconfirmed:100,notSent:50})
  }
})

it('keeps case-insensitive gap filling and provider-specific fields', async () => {
  const plan = planBulkAdd(['Prod|first|a','prod|second|b'],['PROD 1','Prod 3'],{isCloudflareAi:true})
  assert.deepEqual(plan.map(p=>p.name),['Prod 2','prod 4'])
  let saved: any[] = []
  await saveBulkConnections(plan, 'cloudflare-ai', false, async batch => {
    saved=batch; return {results:batch.map(()=>({success:true}))}
  },()=>{})
  assert.equal(saved[1].providerSpecificData.accountId,'b')
})

it('routes cloudflare-ai lines without an accountId off the bulk endpoint', () => {
  const plan = planBulkAdd(['main|sk-1|acc123', 'sk-bare', 'named|sk-2'], [], { isCloudflareAi: true })
  const [bulk, single] = splitBulkPlan(plan, 'cloudflare-ai')
  assert.deepEqual(bulk.map((e) => e.name), ['main 1'])
  assert.deepEqual(single.map((e) => e.apiKey), ['sk-bare', 'sk-2'])
  assert.deepEqual(splitBulkPlan(plan, 'openai'), [plan, []])
})
