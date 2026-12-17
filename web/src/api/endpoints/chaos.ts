import type { ChaosConfig, ChaosRunInput, ChaosRunResult } from '../types'
import { request } from '../runtime'

const chaosEndpoints = {
  getChaosConfig: () => request<{ config: ChaosConfig }>('/api/chaos/config'),
  updateChaosConfig: (config: Partial<ChaosConfig>) =>
    request<{ config: ChaosConfig; message: string }>('/api/chaos/config', {
      method: 'PUT',
      body: JSON.stringify(config),
    }),
  resetChaosConfig: () =>
    request<{ config: ChaosConfig; message: string }>('/api/chaos/config', {
      method: 'DELETE',
    }),
  runChaos: (input: ChaosRunInput) =>
    request<ChaosRunResult>('/api/chaos/run', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
}

export default chaosEndpoints
