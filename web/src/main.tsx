import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { Direction } from 'radix-ui'

import type { Me } from './lib/me'
import { queryClient } from './lib/queryClient'
import { router } from './router'
import { initI18n, isRightToLeft, syncAccountLocale } from './lib/i18n'
import { preloadPage } from './lib/preloadPage'
import { installSessionLifecycle } from './lib/session-lifecycle'
import { forgetNext } from './features/auth/ssoSearch'
import './index.css'

installSessionLifecycle()
if (window.location.pathname !== '/login') forgetNext()

// Follow the account's language once the profile loads.
queryClient.getQueryCache().subscribe((event) => {
  if (event.type !== 'updated' || event.action.type !== 'success' || event.action.manual || event.query.queryKey[0] !== 'me') return
  const data = event.query.state.data as Me | undefined
  if (data) syncAccountLocale(data.preferences?.locale, data.user.id)
})

// Load the chosen language's messages before the first render so nothing flashes in English.
void initI18n().finally(() => {
  // After the messages, because a few labels are captured when a page's code loads.
  preloadPage(router)
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      {/* Menus, submenus and sliders follow the text direction (Arabic is right to left). */}
      <Direction.Provider dir={isRightToLeft() ? 'rtl' : 'ltr'}>
        <QueryClientProvider client={queryClient}>
          <RouterProvider router={router} />
        </QueryClientProvider>
      </Direction.Provider>
    </StrictMode>,
  )
})
