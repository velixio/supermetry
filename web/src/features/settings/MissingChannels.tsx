import { useState } from 'react'

import { uiAlerts as t } from '@/messages/uiAlerts'

import { useChannels } from './notificationApi'

/**
 * The channels of the organisation for a form that edits a stored selection.
 * Call refresh when the form opens: known is true once a list read after that
 * has arrived. Only then does a selected channel that is not in it no longer exist.
 */
export function useFormChannels(orgId: number) {
  const channels = useChannels(orgId)
  const [openedAt, setOpenedAt] = useState(0)
  const refresh = () => {
    setOpenedAt(Date.now())
    void channels.refetch()
  }
  return { channels, known: channels.data !== undefined && channels.dataUpdatedAt >= openedAt, refresh }
}

/** The ids that can still be chosen; all of them while the channels are not known. */
export function availableChannelIds(ids: number[], channels: { id: number }[], known: boolean): number[] {
  return known ? ids.filter((id) => channels.some((channel) => channel.id === id)) : ids
}

/** Says how many selected channels are gone. Always rendered, so that a screen reader hears the text when it arrives. */
export function MissingChannels({ count }: { count: number }) {
  return <p aria-live="polite" className={count > 0 ? 'text-sm text-warning' : 'sr-only'}>{count > 0 ? t.common.missingChannels(count) : null}</p>
}
