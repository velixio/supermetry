import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { pagesSiteSites } from '@/messages/pagesSiteSites'

import { useCreateDemo, useDismissDemoPrompt, type DemoOrganization } from './useDemo'

export function DemoChoice({
  org,
  onDismissed,
}: {
  org: DemoOrganization
  onDismissed: () => void
}) {
  const t = pagesSiteSites.demo.choice
  const create = useCreateDemo(org)
  const dismiss = useDismissDemoPrompt()
  const error = create.error ?? dismiss.error

  return (
    <Alert>
      <AlertTitle>{t.title}</AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-3">
        <p>{t.description}</p>
        <div className="flex flex-wrap gap-2">
          <Button
            type="button"
            disabled={create.isPending || dismiss.isPending}
            onClick={() => create.mutate()}
          >
            {create.isPending ? t.creating : t.explore}
          </Button>
          <Button
            type="button"
            variant="ghost"
            disabled={create.isPending || dismiss.isPending}
            onClick={() => dismiss.mutate(undefined, { onSuccess: onDismissed })}
          >
            {t.skip}
          </Button>
        </div>
        {error ? <p role="alert">{error instanceof Error ? error.message : t.failed}</p> : null}
      </AlertDescription>
    </Alert>
  )
}
