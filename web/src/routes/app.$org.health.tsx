import { createFileRoute } from "@tanstack/react-router";
import { HealthPage } from "@/features/health/HealthPage";
import { useOrganization } from "@/features/settings/routeContext";
import { useMe } from "./app.$org";

export const Route = createFileRoute("/app/$org/health")({ component: HealthRoute });

function HealthRoute() {
  const { org } = Route.useParams();
  const membership = useOrganization(org);
  const me = useMe();
  if (!membership) return null;
  // Whoever may delete a profile sees what became of it.
  const canDelete = membership.role === "owner" || membership.role === "admin";
  return (
    <HealthPage
      orgId={membership.org.id}
      version={me.data?.version}
      storagesOrg={membership.role === "owner" ? org : undefined}
      siteNames={Object.fromEntries(membership.sites.map((site) => [site.id, site.name]))}
      appSites={membership.sites.filter((site) => site.kind === "app").map((site) => ({ id: site.id, name: site.name }))}
      erasureSites={canDelete ? membership.sites.map((site) => ({ id: site.id, name: site.name, timezone: site.timezone ?? "UTC" })) : []}
    />
  );
}
