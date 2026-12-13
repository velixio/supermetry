import { Link } from '@tanstack/react-router'

import { PageContainer } from '@/components/PageContainer'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/button'
import { DeletedOrgsList } from './DeletedOrgsList'
import { pagesReportLifecycle } from '@/messages/pagesReportLifecycle'

export function NoOrgScreen({ navigate }: { navigate: (path: string) => void }) {
  return (
    <PageContainer width="narrow">
      <PageHeader
        title={pagesReportLifecycle.noOrg.title}
        description={pagesReportLifecycle.noOrg.description}
        actions={<Button asChild><Link to="/app/account/organizations/new">{pagesReportLifecycle.noOrg.create}</Link></Button>}
      />
      <DeletedOrgsList navigate={navigate} />
    </PageContainer>
  )
}
