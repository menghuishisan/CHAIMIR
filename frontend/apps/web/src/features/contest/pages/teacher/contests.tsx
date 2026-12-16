// 教师赛事列表只展示本人可管理的赛事，完整读取后按正式状态筛选并跨页排序。

import { useMemo, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { Bug, Plus, Trophy } from 'lucide-react'
import { ContestStatus, type Contest } from '@chaimir/api-client'
import {
  Empty,
  FilterBar,
  DataPanel,
  Button,
  buttonVariants,
  Icon,
  PageHeader,
  PageScaffold,
  Pagination,
  SegmentedControl,
  StatusIndicator,
  Table,
  cn,
  type TableColumn,
  SearchBox,
} from '@chaimir/ui'
import { api } from '../../../../app/api'
import { useSession } from '../../../../components/RoleGuard/session'
import { ResourceError } from '../../../../components/ResourceState'
import { useAsyncResource, useClientPagination, useUrlState } from '../../../../hooks'
import { collectAllPages } from '../../../../utils/allPages'
import { formatDateTime } from '../../../../utils/formatters'
import { CONTEST_STATUS_OPTIONS, contestModeLabel, contestStatusLabel, teamModeLabel } from '../../../../utils/labels/contest'
import { ContestFormModal } from '../../components/ContestFormModal'
import { ContestNextStepButton } from '../../components/ContestNextStep'
import { sortTeacherContests } from '../../contestOrder'
import { contestTimeHint, contestTimeline } from '../../contestTimeline'
import { canManageContest } from '../../rules'
import { contestStatusTone } from '../../statusPresentation'

/** 前端分页的每页行数(与后端默认页大小一致) */
const PAGE_SIZE = 20

const STATUS_OPTIONS = [
  ...CONTEST_STATUS_OPTIONS,
  { value: 'all', label: '全部' },
]

/** 地址参数:status 是分段,q 是搜索词;页码在 page */
const CONTESTS_QUERY = {
  status: { defaultValue: 'all', allowed: STATUS_OPTIONS.map((option) => option.value) },
  q: { defaultValue: '' },
} as const

/**
 * TeacherContestsPage 列出自己能管理的赛事,行内推进赛程;新建赛事后直接进入详情编排赛题。
 */
export default function TeacherContestsPage() {
  const navigate = useNavigate()
  const { me } = useSession()
  const [query, setQuery] = useUrlState(CONTESTS_QUERY)
  const [createOpen, setCreateOpen] = useState(false)

  const contests = useAsyncResource(
    () =>
      collectAllPages(
        (params) => api.contest.getContests({ keyword: query.q || undefined, ...params }),
      ),
    [query.q],
    () => false,
  )
  // 只列自己能管理的(组织者本人或学校管理员),其余赛事点进去也只会被拒绝
  const manageable = useMemo(
    () => (contests.data ?? []).filter((contest) => canManageContest(contest, me.account)),
    [contests.data, me.account],
  )

  const counts = useMemo(() => {
    const result: Record<string, number> = { all: 0 }
    for (const contest of manageable) {
      result[contest.status] = (result[contest.status] ?? 0) + 1
      result.all += 1
    }
    return result
  }, [manageable])

  const visible = useMemo(
    () =>
      sortTeacherContests(
        manageable.filter(
          (contest) => query.status === 'all' || String(contest.status) === query.status,
        ),
      ),
    [manageable, query.status],
  )
  const loaded = contests.status === 'success' || contests.status === 'empty'
  const { page, pageItems, setPage, total } = useClientPagination(loaded ? visible : null, PAGE_SIZE)
  const filtered = query.status !== 'all' || query.q !== ''

  const columns: TableColumn<Contest>[] = [
    {
      key: 'name',
      header: '赛事',
      primary: true,
      render: (contest) => <span className="line-clamp-2 font-medium text-ink">{contest.name}</span>,
    },
    {
      key: 'mode',
      header: '赛制',
      render: (contest) => (
        <span className="whitespace-nowrap text-ink-sub">
          {contestModeLabel(contest.mode)} · {teamModeLabel(contest.team_mode)}
        </span>
      ),
    },
    {
      key: 'status',
      header: '状态',
      render: (contest) => (
        <StatusIndicator tone={contestStatusTone(contest.status)} label={contestStatusLabel(contest.status)} />
      ),
    },
    {
      key: 'time',
      header: '关键时间',
      render: (contest) => <ContestKeyTime contest={contest} />,
    },
    {
      key: 'next',
      header: '下一步',
      align: 'right',
      render: (contest) => <ContestNextStepButton contest={contest} placement="row" onDone={contests.reload} />,
    },
  ]

  return (
    <PageScaffold>
      <PageHeader
        title="赛事组织"
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Link to="/teacher/vuln-workshop" className={buttonVariants({ variant: 'outline' })}>
              <Icon icon={Bug} size="sm" />
              漏洞题工坊
            </Link>
            <Button variant="primary" leftIcon={Plus} onClick={() => setCreateOpen(true)}>
              新建赛事
            </Button>
          </div>
        }
      />

      <DataPanel
        label="赛事列表"
        filter={
          <FilterBar label="赛事列表筛选">
            <SegmentedControl
              aria-label="按赛事状态筛选"
              options={STATUS_OPTIONS.map((option) => ({
                ...option,
                count: loaded ? counts[option.value] ?? 0 : undefined,
              }))}
              value={query.status}
              onValueChange={(value) => setQuery({ status: value })}
              className="max-w-full overflow-x-auto"
            />
            <SearchBox label="搜索赛事" placeholder="搜索赛事名称" value={query.q} onSearch={(value) => setQuery({ q: value })} />
          </FilterBar>
        }
        footer={
          contests.status === 'success' && (
            <Pagination page={page} pageSize={PAGE_SIZE} total={total} onPageChange={setPage} />
          )
        }
      >
        {contests.status === 'error' ? (
          <ResourceError resource={contests} />
        ) : loaded && pageItems.length === 0 ? (
          <Empty
            icon={Trophy}
            title={filtered ? '没有符合条件的赛事' : '还没有赛事'}
            description={filtered ? '换个状态或关键词试试。' : '新建赛事后编排赛题,发布即可开放报名。'}
            action={filtered ? (
              <Button variant="outline" onClick={() => setQuery({ status: 'all', q: '' })}>
                看全部赛事
              </Button>
            ) : (
              <Button variant="primary" leftIcon={Plus} onClick={() => setCreateOpen(true)}>
                新建赛事
              </Button>
            )}
          />
        ) : (
          <Table
            columns={columns}
            elevated={false}
            data={pageItems}
            rowKey={(contest) => contest.id}
            loading={!loaded}
            getRowHref={(contest) => `/teacher/contests/${contest.id}`}
            onNavigate={(href) => navigate(href)}
            // <md 换行卡(§6.4.1 规则 3):赛事名一行、赛制与关键时间一行,状态在右;下一步在详情页做
            mobileCard={(contest) => ({
              title: contest.name,
              meta: `${contestModeLabel(contest.mode)} · ${contestTimeHint(contest) ?? formatDateTime(contest.start_at)}`,
              badge: (
                <StatusIndicator tone={contestStatusTone(contest.status)} label={contestStatusLabel(contest.status)} />
              ),
            })}
          />
        )}
      </DataPanel>

      {createOpen ? (
        <ContestFormModal
          onClose={() => setCreateOpen(false)}
          onSaved={(saved) => {
            setCreateOpen(false)
            navigate(`/teacher/contests/${saved.id}`)
          }}
        />
      ) : null}
    </PageScaffold>
  )
}

/**
 * ContestKeyTime 当前阶段的关键时间:上行是倒计时或结果(「报名还剩 2 天」「距结束 3 小时」「3 天内须发布」),
 * 下行是下一个赛程节点的完整时刻(草稿的发布期限就是报名截止,所以草稿显示报名截止);
 * 已结束的只留上行。报名截止已过的草稿用警示色。
 */
function ContestKeyTime({ contest }: { contest: Contest }) {
  const hint = contestTimeHint(contest)
  const nodes = contestTimeline(contest)
  const next =
    contest.status === ContestStatus.DRAFT
      ? nodes.find((node) => node.key === 'signup_end')
      : nodes.find((node) => node.state === 'upcoming')
  const overdueDraft = hint === '报名截止时间已过'
  return (
    <span className="flex flex-col">
      <span className={cn('whitespace-nowrap font-medium tabular-nums', overdueDraft ? 'text-warning' : 'text-ink')}>
        {hint ?? '—'}
      </span>
      {next && !overdueDraft ? (
        <span className="whitespace-nowrap font-mono text-xs tabular-nums text-ink-sub">
          {next.label} {formatDateTime(next.at)}
        </span>
      ) : null}
    </span>
  )
}
