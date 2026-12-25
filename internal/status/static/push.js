// The service worker: it shows the notifications, even when the page is closed.
self.addEventListener('push', event => {
  const { title, body, url } = event.data.json()
  // With the tag, the same message sent twice shows only one notification.
  event.waitUntil(self.registration.showNotification(title, { body, icon: 'logo.svg', data: url, tag: title }))
})
self.addEventListener('notificationclick', event => {
  event.notification.close()
  event.waitUntil(self.clients.openWindow(event.notification.data))
})
