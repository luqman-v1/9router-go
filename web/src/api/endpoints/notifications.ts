import type { NotificationActionResult, NotificationsList } from '../types'
import { request } from '../runtime'

// Trust inbox (issue #2664): the durable notification list the dashboard bell
// reads. The POST action names the mutation, the same shape Pro's route takes.
const notificationsEndpoints = {
  getNotifications: (unreadOnly = false) =>
    request<NotificationsList>(`/api/notifications${unreadOnly ? '?unread=1' : ''}`),
  notificationAction: (action: Record<string, unknown>) =>
    request<NotificationActionResult>('/api/notifications', {
      method: 'POST',
      body: JSON.stringify(action),
    }),
}

export default notificationsEndpoints
