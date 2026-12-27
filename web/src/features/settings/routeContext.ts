import { resolveSite } from "@/lib/matchSite";
import { useMe } from "@/routes/app.$org";

export function useOrganization(orgSlug: string) {
  const me = useMe();
  return me.data?.memberships.find(
    (membership) => membership.org.slug === orgSlug,
  );
}

export function useSite(orgSlug: string, siteSlug: string) {
  const membership = useOrganization(orgSlug);
  const site = resolveSite(membership?.sites, siteSlug);
  return { membership, site };
}
