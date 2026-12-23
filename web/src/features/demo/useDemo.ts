import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'

import { createDemo, dismissDemoPrompt } from './api'
import { defaultSearch } from '@/lib/search'

export type DemoOrganization = { id: number; slug: string }

function browserTimezone(): string {
  return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
}

export function useCreateDemo(org: DemoOrganization, onError?: (error: Error) => void) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: () => createDemo(org.id, browserTimezone()),
    onSuccess: async (site) => {
      void queryClient.invalidateQueries({ queryKey: ['me'] })
      await navigate({
        to: '/app/$org/$site',
        params: { org: org.slug, site: site.slug ?? site.public_id },
        search: defaultSearch(),
      })
    },
    onError,
  })
}

export function useDismissDemoPrompt() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: dismissDemoPrompt,
    onSuccess: () => {
      queryClient.setQueriesData<{ demo_prompt_dismissed?: boolean }>(
        { queryKey: ['me'] },
        (me) => me ? { ...me, demo_prompt_dismissed: true } : me,
      )
    },
  })
}
