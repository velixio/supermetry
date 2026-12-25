import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { mainAdmin } from '@/messages/mainAdmin'

/** Shown instead of the instance administration pages when an operator manages the instance. */
export function ManagedNotice() {
  return (
    <PageContainer width="narrow">
      <section aria-labelledby="managed-notice-title" className="flex flex-col items-start gap-4 py-8">
        <PageHeader titleId="managed-notice-title" title={mainAdmin.managedTitle} />
        <p className="text-sm text-muted-foreground">{mainAdmin.managedBody}</p>
        <Button asChild variant="outline" className="max-sm:min-h-11"><Link to="/app">{mainAdmin.managedBack}</Link></Button>
      </section>
    </PageContainer>
  )
}
