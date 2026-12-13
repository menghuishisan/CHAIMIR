package notify

import "sort"

var notificationCatalog = map[string]notificationTemplate{
	"account.opened":         {TitleTpl: "账号已开通", ContentTpl: "你的平台账号已开通,请按学校通知完成登录与安全设置。", Force: true},
	"account.security":       {TitleTpl: "账号安全提醒", ContentTpl: "{{action}} 已完成。如非本人操作,请立即联系管理员。", Force: true},
	"assignment.published":   {TitleTpl: "新作业已发布", ContentTpl: "{{course}} 发布了新作业 {{assignment}},请及时查看。"},
	"assignment.due":         {TitleTpl: "作业即将截止", ContentTpl: "{{course}} 的 {{assignment}} 将于 {{due}} 截止,请合理安排提交。"},
	"experiment.timeout":     {TitleTpl: "实验即将超时", ContentTpl: "{{experiment}} 的实验环境将于 {{deadline}} 到期,请及时保存进度。"},
	"experiment.completed":   {TitleTpl: "实验结果已更新", ContentTpl: "{{experiment}} 的实验结果已更新,请前往课程查看。"},
	"contest.registration":   {TitleTpl: "竞赛报名状态更新", ContentTpl: "{{contest}} 的报名状态已更新,请查看竞赛页面。"},
	"contest.started":        {TitleTpl: "竞赛已开始", ContentTpl: "{{contest}} 已开始,请在规定时间内参赛。", Force: true},
	"contest.safety_paused":  {TitleTpl: "竞赛安全暂停", ContentTpl: "{{contest}} 因镜像安全撤销已暂停。处置完成后,请返回竞赛页面查看新的安排。", Force: true},
	"contest.safety_resumed": {TitleTpl: "竞赛已恢复", ContentTpl: "{{contest}} 的安全暂停已解除,请返回竞赛页面查看新的赛程或对局。", Force: true},
	"grade.review":           {TitleTpl: "成绩审核状态更新", ContentTpl: "{{course}} 的成绩审核状态已更新: {{status}}。", Force: true},
	"grade.appeal":           {TitleTpl: "成绩申诉状态更新", ContentTpl: "{{course}} 的成绩申诉状态已更新: {{status}}。", Force: true},
	"grade.warning":          {TitleTpl: "学业预警提醒", ContentTpl: "你的当前 GPA 为 {{gpa}},已触发学业预警,请及时查看并处理。", Force: true},
	"system.maintenance":     {TitleTpl: "系统维护通知", ContentTpl: "{{title}}: {{time}}。", Force: true},
	"system.alert":           {TitleTpl: "系统告警通知", ContentTpl: "{{message}}", Force: true},
}

func notificationTemplateForType(typ string) (notificationTemplate, bool) {
	template, ok := notificationCatalog[typ]
	return template, ok
}

func notificationTypes() []string {
	types := make([]string, 0, len(notificationCatalog))
	for typ := range notificationCatalog {
		types = append(types, typ)
	}
	sort.Strings(types)
	return types
}
