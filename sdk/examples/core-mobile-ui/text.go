package main

import "strings"

type lang int

const (
	langEn lang = iota
	langZh
)

func langOf(locale string) lang {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh") {
		return langZh
	}
	return langEn
}

type textPair struct {
	en string
	zh string
}

func (p textPair) in(l lang) string {
	if l == langZh {
		return p.zh
	}
	return p.en
}

var (
	txtSessionTree    = textPair{"Session Tree", "会话树"}
	txtExecutionPools = textPair{"Execution Pools", "执行池"}
	txtOverview       = textPair{"Overview", "概览"}
	txtRunning        = textPair{"Running", "运行中"}
	txtAttention      = textPair{"Attention", "需关注"}
	txtNeedsYou       = textPair{"Needs You", "待你处理"}
	txtTrees          = textPair{"Trees", "会话树"}
	txtViewAll        = textPair{"All", "全部"}
	txtViewAttention  = textPair{"Attention", "需关注"}
	txtViewRunning    = textPair{"Running", "运行中"}
	txtViewHistory    = textPair{"History", "历史"}
	txtFilter         = textPair{"View", "视图"}
	txtSessionsRoot   = textPair{"Sessions", "全部会话"}
	txtNoSessions     = textPair{"No sessions in this view", "当前视图下暂无会话"}
	txtNoChildren     = textPair{"No child sessions", "暂无子会话"}
	txtChildSessions  = textPair{"Child Sessions", "子会话"}
	txtActions        = textPair{"Actions", "操作"}
	txtOpenChat       = textPair{"Open Chat", "打开对话"}
	txtOpenTodo       = textPair{"Open Linked To-do", "打开关联待办"}
	txtResumeSession  = textPair{"Resume Session", "恢复会话"}
	txtCancelSession  = textPair{"Cancel Session", "取消会话"}
	txtCancelConfirm  = textPair{"Cancel this session?", "确认取消该会话吗？"}
	txtBackToRoot     = textPair{"Back to Root", "返回顶层"}
	txtRefresh        = textPair{"Refresh", "刷新"}
	txtResumed        = textPair{"Session resumed", "已恢复会话"}
	txtCanceled       = textPair{"Session canceled", "已取消会话"}
	txtNodeMissing    = textPair{"Session is no longer in the tree", "该会话已不在会话树中"}
	txtProject        = textPair{"Project", "项目"}
	txtMachine        = textPair{"Machine", "机器"}
	txtBranch         = textPair{"Branch", "分支"}
	txtModel          = textPair{"Model", "模型"}
	txtPool           = textPair{"Pool", "执行池"}
	txtContext        = textPair{"Context", "上下文"}
	txtStatusNeedsYou = textPair{"Needs You", "待处理"}
	txtStatusError    = textPair{"Error", "异常"}
	txtStatusWorking  = textPair{"Running", "运行中"}
	txtStatusUnread   = textPair{"Unread", "未读"}
	txtStatusIdle     = textPair{"Idle", "空闲"}
	txtStatusOffline  = textPair{"Offline", "离线"}
	txtHibernated     = textPair{"Hibernated", "已休眠"}
	txtTabPools       = textPair{"Pools", "执行池"}
	txtTabTopology    = textPair{"Topology", "拓扑域"}
	txtTotalPools     = textPair{"Pools", "执行池"}
	txtReadyPools     = textPair{"Ready", "可用"}
	txtActiveTasks    = textPair{"Active Tasks", "运行任务"}
	txtNoPools        = textPair{"No execution pools configured", "尚未配置执行池"}
	txtNoZones        = textPair{"No topology zones configured", "尚未配置拓扑域"}
	txtReadyMachines  = textPair{"Ready Machines", "就绪机器"}
	txtAvailableSlots = textPair{"Slots", "可用槽位"}
	txtUnlimited      = textPair{"Unlimited", "不限"}
	txtStrategy       = textPair{"Strategy", "调度策略"}
	txtKind           = textPair{"Kind", "类型"}
	txtTestResolve    = textPair{"Test Resolve", "测试调度解析"}
	txtBackToPools    = textPair{"Back to Pools", "返回列表"}
	txtResolveResult  = textPair{"Last Resolve", "最近解析结果"}
	txtResolvedOK     = textPair{"Resolved target machine", "已解析到目标机器"}
	txtPoolNotFound   = textPair{"Execution pool not found", "未找到该执行池"}
	txtUnknownAction  = textPair{"Unknown action", "未知操作"}
	txtHubUnavailable = textPair{"Hub API is not configured", "未配置 Hub API 连接"}
	txtZones          = textPair{"Zones", "网络拓扑域"}
	txtDisabled       = textPair{"Disabled", "已停用"}
	txtReady          = textPair{"Ready", "就绪"}
	txtUnavailable    = textPair{"No Ready Host", "无就绪机器"}
)
