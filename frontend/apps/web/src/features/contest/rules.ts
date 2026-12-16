// contest rules 文件维护竞赛页面共享的业务判断。

import {
  BattleRole,
  BattleRule,
  ContestStatus,
  UserRole,
  type Account,
  type Contest,
} from '@chaimir/api-client'

/**
 * canManageContest 与后端 canManageContest 同一口径:组织者本人或学校管理员。
 * 教师赛事列表接口返回本校全部赛事,但详情、状态流转、对局监控都只对能管理的人开放,
 * 列表里只显示这些,不给点进去就报错的行。
 */
export function canManageContest(contest: Pick<Contest, 'organizer_id'>, account: Pick<Account, 'id' | 'roles'>): boolean {
  return contest.organizer_id === account.id || account.roles.includes(UserRole.SCHOOL_ADMIN)
}

export function shouldRefreshContest(status: ContestStatus): boolean {
  return status === ContestStatus.SIGNUP || isContestAnswerable(status) || status === ContestStatus.ENDED
}

/** 进行中和封榜期均可提交;封榜只影响榜单的公开更新。 */
export function isContestAnswerable(status: ContestStatus): boolean {
  return status === ContestStatus.RUNNING || status === ContestStatus.FROZEN
}

/** 封榜期榜单不再更新,页面据此提示用户当前名次可能与最终结果不同。 */
export function isContestLeaderboardFrozen(status: ContestStatus): boolean {
  return status === ContestStatus.FROZEN
}

/**
 * battleEntryRoles 返回某个对抗规则下可以入场的角色。
 * 撮合器只接受「攻 vs 守」或「策略 vs 策略」,故入场角色由规则唯一决定 ——
 * 让教师另选一遍只会造出撮合器永远配不上的组合。
 */
export function battleEntryRoles(rule: BattleRule): BattleRole[] {
  return rule === BattleRule.GAME
    ? [BattleRole.STRATEGY]
    : [BattleRole.ATTACK, BattleRole.DEFENSE]
}
