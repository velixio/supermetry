import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient, type QueryClient, type QueryKey } from '@tanstack/react-query'

import { privateRequest } from '@/features/settings/privateApi'
import type { components } from '@/lib/api.gen'

import { appQuery, type AppSearch, type FeedbackFilter } from './search'
import { toastError } from '@/lib/toastError'

export type AppOverviewData = components['schemas']['AppOverview']
export type AppIssueRow = components['schemas']['AppIssueRow']
export type AppIssueList = components['schemas']['AppIssueList']
export type AppIssueDetailData = components['schemas']['AppIssueDetail']
export type AppIssueBreakdowns = components['schemas']['AppIssueBreakdowns']
export type AppIssueEvents = components['schemas']['AppIssueEvents']
export type AppIssueStatus = components['schemas']['AppIssueStatus']
export type AppIssueChange = components['schemas']['AppIssueChange']
export type AppIssueComment = components['schemas']['AppIssueComment']
export type AppIssueBulkResult = components['schemas']['AppIssueBulkResult']
export type AppSavedView = components['schemas']['AppSavedView']
export type AppIssueActivity = components['schemas']['AppIssueActivity']
export type AppFeedback = components['schemas']['AppFeedback']
export type AppMergedIssue = components['schemas']['AppMergedIssue']
export type AppCompatibilityData = components['schemas']['AppCompatibility']
export type AppReleasesData = components['schemas']['AppReleases']
export type AppPlatformsData = components['schemas']['AppPlatforms']
export type AppDebugFilesData = components['schemas']['AppDebugFiles']
export type AppDeploysData = components['schemas']['AppDeploys']
export type AppDeployRow = AppDeploysData['deploys'][number]
export type AppReleaseDetailData = components['schemas']['AppReleaseDetail']
export type AppReleaseComparisonData = components['schemas']['AppReleaseComparison']

const base = (siteId: number) => `/api/private/sites/${siteId}/app`

export function useAppOverview(siteId: number, search: AppSearch, timezone: string, options: { refetchInterval?: number | false } = {}) {
  const query = appQuery(search, timezone).toString()
  return useQuery({ queryKey: ['app-overview', siteId, query], queryFn: ({ signal }) => privateRequest<AppOverviewData>('GET', `${base(siteId)}/overview?${query}`, { signal }), ...options })
}

export function useAppIssues(siteId: number, search: AppSearch, timezone: string, extra: Record<string, string | number | undefined> = {}) {
  const query = appQuery(search, timezone, extra).toString()
  return useQuery({ queryKey: ['app-issues', siteId, query], queryFn: ({ signal }) => privateRequest<AppIssueList>('GET', `${base(siteId)}/issues?${query}`, { signal }) })
}

export function useAppIssue(siteId: number, issueId: number, search: AppSearch, timezone: string, { enabled = true } = {}) {
  const query = appQuery(search, timezone).toString()
  return useQuery({ queryKey: ['app-issue', siteId, issueId, query], queryFn: ({ signal }) => privateRequest<AppIssueDetailData>('GET', `${base(siteId)}/issues/${issueId}?${query}&breakdowns=false`, { signal }), enabled })
}

/** Counting them can take seconds. It starts after the issue, so that it does not hold up the rest of the page where few database connections are allowed. */
export function useIssueBreakdowns(siteId: number, issueId: number, search: AppSearch, timezone: string, enabled: boolean) {
  const query = appQuery(search, timezone).toString()
  return useQuery({
    queryKey: ['app-issue-breakdowns', siteId, issueId, query],
    queryFn: ({ signal }) => privateRequest<AppIssueBreakdowns>('GET', `${base(siteId)}/issues/${issueId}/breakdowns?${query}`, { signal }),
    enabled,
    retry: false,
  })
}

export const EVENTS_PAGE = 10
export type EventOrder = 'newest' | 'oldest'

/** One page of the issue's events; cursor is the previous page's next_cursor, empty for the first page. */
export function useIssueEvents(siteId: number, issueId: number, search: AppSearch, timezone: string, order: EventOrder, cursor: string) {
  const query = appQuery(search, timezone, { order, limit: EVENTS_PAGE, cursor }).toString()
  return useQuery({
    queryKey: ['app-issue-events', siteId, issueId, query],
    queryFn: ({ signal }) => privateRequest<AppIssueEvents>('GET', `${base(siteId)}/issues/${issueId}/events?${query}`, { signal }),
    placeholderData: keepPreviousData,
  })
}

export function useAppCompatibility(siteId: number, search: AppSearch, timezone: string) {
  const query = appQuery(search, timezone).toString()
  return useQuery({ queryKey: ['app-compatibility', siteId, query], queryFn: ({ signal }) => privateRequest<AppCompatibilityData>('GET', `${base(siteId)}/compatibility?${query}`, { signal }) })
}

export function useAppReleases(siteId: number, search: AppSearch, timezone: string, { enabled = true } = {}) {
  const query = appQuery(search, timezone).toString()
  return useQuery({ queryKey: ['app-releases', siteId, query], queryFn: ({ signal }) => privateRequest<AppReleasesData>('GET', `${base(siteId)}/releases?${query}`, { signal }), enabled })
}

export function useAppDeploys(siteId: number, search: AppSearch, timezone: string, release?: string) {
  const query = appQuery(search, timezone, { release }).toString()
  return useQuery({ queryKey: ['app-deploys', siteId, query], queryFn: ({ signal }) => privateRequest<AppDeploysData>('GET', `${base(siteId)}/deploys?${query}`, { signal }) })
}

export function useAppRelease(siteId: number, release: string, search: AppSearch, timezone: string) {
  const query = appQuery({ ...search, release: undefined }, timezone).toString()
  return useQuery({ queryKey: ['app-release', siteId, release, query], queryFn: ({ signal }) => privateRequest<AppReleaseDetailData>('GET', `${base(siteId)}/releases/${encodeURIComponent(release)}?${query}`, { signal }) })
}

export function useCompareReleases(siteId: number, a: string, b: string, search: AppSearch, timezone: string) {
  const query = appQuery({ ...search, release: undefined }, timezone, { a, b }).toString()
  return useQuery({ queryKey: ['app-release-compare', siteId, query], queryFn: ({ signal }) => privateRequest<AppReleaseComparisonData>('GET', `${base(siteId)}/releases/compare?${query}`, { signal }), enabled: a !== '' && b !== '' })
}

export function useAppPlatforms(siteId: number, search: AppSearch, timezone: string) {
  const query = appQuery(search, timezone).toString()
  return useQuery({ queryKey: ['app-platforms', siteId, query], queryFn: ({ signal }) => privateRequest<AppPlatformsData>('GET', `${base(siteId)}/platforms?${query}`, { signal }) })
}

export function useAppDebugFiles(siteId: number) {
  return useQuery({ queryKey: ['app-debug-files', siteId], queryFn: () => privateRequest<AppDebugFilesData>('GET', `${base(siteId)}/debug-files`) })
}

export function useDeleteDebugFile(siteId: number) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => privateRequest<void>('DELETE', `${base(siteId)}/debug-files/${id}`),
    onSuccess: () => client.invalidateQueries({ queryKey: ['app-debug-files', siteId] }),
  })
}

export type StatusChange = { status: 'open' | 'resolved' | 'ignored'; resolved_in_release?: string }

/** Optimistic status change for one issue: the cached detail flips at once and is restored if the PATCH fails. */
export function useSetIssueStatus(siteId: number, issueId: number) {
  const client = useQueryClient()
  const detailKey = ['app-issue', siteId, issueId]
  return useMutation({
    mutationFn: (change: StatusChange) => privateRequest<AppIssueStatus>('PATCH', `${base(siteId)}/issues/${issueId}`, { body: change }),
    onMutate: (change) => showChange(client, detailKey, (data) => ({
      ...data,
      status: change.status,
      ...(change.status === data.status ? {} : { snooze_until: null, snooze_events: null, snooze_users: null }),
      resolved_in_release: change.status === 'resolved' && change.resolved_in_release && change.resolved_in_release !== 'next' ? change.resolved_in_release : null,
      resolved_next: change.status === 'resolved' && change.resolved_in_release === 'next',
    })),
    onError: (_error, _change, cached) => takeBack(client, cached),
    onSettled: () => Promise.all([
      client.invalidateQueries({ queryKey: detailKey }),
      client.invalidateQueries({ queryKey: ['app-issues', siteId] }),
      client.invalidateQueries({ queryKey: ['app-overview', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issue-activity', siteId, issueId] }),
    ]),
  })
}

type CachedIssue = { key: QueryKey; before: AppIssueDetailData; after: AppIssueDetailData }

/** Shows a change in every cached copy of the issue at once. */
async function showChange(client: QueryClient, detailKey: QueryKey, change: (data: AppIssueDetailData) => AppIssueDetailData): Promise<CachedIssue[]> {
  await client.cancelQueries({ queryKey: detailKey })
  return client.getQueriesData<AppIssueDetailData>({ queryKey: detailKey }).flatMap(([key, before]) => {
    if (!before) return []
    const after = change(before)
    client.setQueryData(key, after)
    return [{ key, before, after }]
  })
}

/** Puts back what a failed change had changed, and nothing else: another change may have come in between. */
function takeBack(client: QueryClient, cached: CachedIssue[] = []) {
  for (const { key, before, after } of cached) {
    client.setQueryData<AppIssueDetailData>(key, (now) => {
      if (!now) return now
      const fields = (Object.keys(after) as (keyof AppIssueDetailData)[]).filter((field) => after[field] !== before[field] && now[field] === after[field])
      return { ...now, ...Object.fromEntries(fields.map((field) => [field, before[field]])) }
    })
  }
}

/** The issue as the server will have it after the change. */
function withChange(data: AppIssueDetailData, change: AppIssueChange, members: AppAssignees['members']): AppIssueDetailData {
  const next = { ...data }
  if (change.priority) next.priority = change.priority
  if (change.assignee !== undefined) {
    next.assignee_user_id = change.assignee || null
    next.assignee_name = members.find((member) => member.user_id === change.assignee)?.name ?? ''
  }
  if (change.archive !== undefined || change.snooze) {
    next.status = change.snooze ? 'ignored' : change.archive ? 'archived' : 'open'
    next.snooze_until = change.snooze?.until ?? null
    next.snooze_events = change.snooze?.events ?? null
    next.snooze_users = change.snooze?.users ?? null
  }
  return next
}

/**
 * Assignee, priority, snooze, archive and GitHub link changes; every one adds a timeline row, so the activity refetches.
 * The cached detail changes at once: the issue may be on the page as last loaded, while the server refuses the filters.
 */
export function useUpdateIssue(siteId: number, issueId: number) {
  const client = useQueryClient()
  const detailKey = ['app-issue', siteId, issueId]
  return useMutation({
    mutationFn: (change: AppIssueChange) => privateRequest<AppIssueStatus>('PATCH', `${base(siteId)}/issues/${issueId}`, { body: change }),
    onMutate: (change) => {
      const members = client.getQueryData<AppAssignees>(['app-assignees', siteId])?.members ?? []
      return showChange(client, detailKey, (data) => withChange(data, change, members))
    },
    onError: (_error, _change, cached) => takeBack(client, cached),
    onSettled: () => Promise.all([
      client.invalidateQueries({ queryKey: detailKey }),
      client.invalidateQueries({ queryKey: ['app-issues', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issue-activity', siteId, issueId] }),
    ]),
  })
}

type AppAssignees = { members: { user_id: number; name: string }[] }

export function useAppAssignees(siteId: number) {
  return useQuery({ queryKey: ['app-assignees', siteId], queryFn: () => privateRequest<AppAssignees>('GET', `${base(siteId)}/assignees`), staleTime: 60_000 })
}

export function useIssueComments(siteId: number, issueId: number) {
  return useQuery({ queryKey: ['app-issue-comments', siteId, issueId], queryFn: () => privateRequest<{ comments: AppIssueComment[] }>('GET', `${base(siteId)}/issues/${issueId}/comments`) })
}

export function useCommentMutations(siteId: number, issueId: number) {
  const client = useQueryClient()
  const refresh = () => Promise.all([
    client.invalidateQueries({ queryKey: ['app-issue-comments', siteId, issueId] }),
    client.invalidateQueries({ queryKey: ['app-issue-activity', siteId, issueId] }),
  ])
  const path = `${base(siteId)}/issues/${issueId}/comments`
  return {
    post: useMutation({ mutationFn: (body: string) => privateRequest<AppIssueComment>('POST', path, { body: { body } }), onSuccess: refresh }),
    remove: useMutation({ mutationFn: (id: number) => privateRequest<void>('DELETE', `${path}/${id}`), onSuccess: refresh }),
  }
}

/** What a bulk action applies to: the checked rows, or everything a search matches (range and filters ride in the URL). */
export type BulkTarget = { ids: number[] } | { query: string; params: string }

export function useBulkIssues(siteId: number) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ target, change }: { target: BulkTarget; change: AppIssueChange }) => {
      if ('ids' in target) return privateRequest<AppIssueBulkResult>('POST', `${base(siteId)}/issues/bulk`, { body: { ids: target.ids, change } })
      return privateRequest<AppIssueBulkResult>('POST', `${base(siteId)}/issues/bulk?${target.params}`, { body: { query: target.query, change } })
    },
    onSettled: () => Promise.all([
      client.invalidateQueries({ queryKey: ['app-issues', siteId] }),
      client.invalidateQueries({ queryKey: ['app-overview', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issue', siteId] }),
    ]),
  })
}

export function useSavedViews(siteId: number) {
  return useQuery({ queryKey: ['app-views', siteId], queryFn: () => privateRequest<{ views: AppSavedView[] }>('GET', `${base(siteId)}/views`) })
}

export function useSavedViewMutations(siteId: number) {
  const client = useQueryClient()
  const refresh = () => client.invalidateQueries({ queryKey: ['app-views', siteId] })
  return {
    create: useMutation({ mutationFn: (view: { name: string; query: string; shared: boolean; sort: string }) => privateRequest<AppSavedView>('POST', `${base(siteId)}/views`, { body: view }), onSuccess: refresh }),
    remove: useMutation({ mutationFn: (id: number) => privateRequest<void>('DELETE', `${base(siteId)}/views/${id}`), onSuccess: refresh, onError: toastError }),
  }
}

export const ACTIVITY_PAGE = 50

/** The timeline, newest first; older pages continue from the last row's time. */
export function useIssueActivity(siteId: number, issueId: number) {
  return useInfiniteQuery({
    queryKey: ['app-issue-activity', siteId, issueId],
    initialPageParam: '',
    queryFn: ({ pageParam }) => privateRequest<{ activity: AppIssueActivity[] }>('GET', `${base(siteId)}/issues/${issueId}/activity?limit=${ACTIVITY_PAGE}${pageParam ? `&before=${encodeURIComponent(pageParam)}` : ''}`),
    getNextPageParam: (last) => (last.activity.length === ACTIVITY_PAGE ? last.activity[last.activity.length - 1].at : undefined),
  })
}

export const FEEDBACK_PAGE = 20

type FeedbackPage = { feedback: AppFeedback[]; more: boolean }

/**
 * Pages of user reports, newest first. The next page continues after the last report, by its time and ID.
 * One report more than a page is asked for, to know whether there is a next page.
 */
function feedbackPages(path: string, filter: Record<string, string> = {}) {
  return {
    initialPageParam: undefined as AppFeedback | undefined,
    queryFn: async ({ pageParam: last, signal }: { pageParam: AppFeedback | undefined; signal: AbortSignal }): Promise<FeedbackPage> => {
      const query = new URLSearchParams({ ...filter, limit: String(FEEDBACK_PAGE + 1), ...(last ? { before: last.at, before_id: String(last.id) } : {}) })
      const { feedback } = await privateRequest<{ feedback: AppFeedback[] }>('GET', `${path}?${query}`, { signal })
      return { feedback: feedback.slice(0, FEEDBACK_PAGE), more: feedback.length > FEEDBACK_PAGE }
    },
    getNextPageParam: (page: FeedbackPage) => (page.more ? page.feedback[FEEDBACK_PAGE - 1] : undefined),
  }
}

/** User reports linked to the issue; the reporter's email is never returned. */
export function useIssueFeedback(siteId: number, issueId: number) {
  return useInfiniteQuery({ queryKey: ['app-issue-feedback', siteId, issueId], ...feedbackPages(`${base(siteId)}/issues/${issueId}/feedback`) })
}

/** All user reports of the project, or only those with or without an issue. */
export function useProjectFeedback(siteId: number, filter: FeedbackFilter, enabled = true) {
  return useInfiniteQuery({ enabled, queryKey: ['app-feedback', siteId, filter], ...feedbackPages(`${base(siteId)}/feedback`, filter === 'all' ? {} : { linked: String(filter === 'linked') }) })
}

export function useMergedIssues(siteId: number, issueId: number) {
  return useQuery({ queryKey: ['app-issue-merged', siteId, issueId], queryFn: ({ signal }) => privateRequest<{ merged: AppMergedIssue[] }>('GET', `${base(siteId)}/issues/${issueId}/merged`, { signal }) })
}

/** Merge other issues into this one, or split merged ones back out by fingerprint hash. */
export function useMergeMutations(siteId: number, issueId: number) {
  const client = useQueryClient()
  const recount = async (id: number) => {
    const queryKey = ['app-issue-breakdowns', siteId, id]
    // A first count from before the merge can still be running, and invalidating alone would keep it.
    await client.cancelQueries({ queryKey })
    await client.invalidateQueries({ queryKey })
  }
  const refresh = (otherIds: number[]) => {
    for (const id of [issueId, ...otherIds]) void recount(id)
    return Promise.all([
      client.invalidateQueries({ queryKey: ['app-issue', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issue-events', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issues', siteId] }),
      client.invalidateQueries({ queryKey: ['app-overview', siteId] }),
      client.invalidateQueries({ queryKey: ['app-issue-merged', siteId, issueId] }),
      client.invalidateQueries({ queryKey: ['app-issue-activity', siteId, issueId] }),
    ])
  }
  const path = `${base(siteId)}/issues/${issueId}`
  return {
    merge: useMutation({ mutationFn: (sourceIds: number[]) => privateRequest<{ merged: number[] }>('POST', `${path}/merge`, { body: { source_ids: sourceIds } }), onSuccess: (_, sourceIds) => refresh(sourceIds) }),
    unmerge: useMutation({ mutationFn: (hash: string) => privateRequest<{ issue_id: number }>('POST', `${path}/unmerge`, { body: { hashes: [hash] } }), onSuccess: ({ issue_id }) => refresh([issue_id]) }),
  }
}
