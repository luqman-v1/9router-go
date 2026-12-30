<script lang="ts">
  import ConnectionsView from './connections/ConnectionsView.svelte'
  import type { ProviderConnection, ProviderNode } from '../api/client'

  interface Props {
    connections?: ProviderConnection[]
    providerNodes?: ProviderNode[]
    onRefresh: () => void
    onToggleConnection: (id: string) => Promise<void>
    onSetConnectionsActive: (ids: string[], active: boolean) => Promise<number>
  }

  let props: Props = $props()
</script>

<ConnectionsView {...props} />
