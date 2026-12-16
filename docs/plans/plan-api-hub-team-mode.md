# Persona Team 模式架构方案:API 过滤/路由层 + 现有单 Agent 执行层

> 基线:`origin/core` @ `b91b161639`。
> 对比分支:`feat/isomorphic-roles-permissions`、`feat/role-deployer-local`、`feat/project-direction-intake`。
> 文中路径默认相对 `server/internal/`。本次调研全程只读:没改仓库文件,没提交,没碰数据库和服务。
> 已纳入的用户追加定调:
> - 双模式 `single_agent` / `team` 并存。
> - 取消「一次性 / 可委派」分类。
> - Team 模式 = 现有单 Agent 当执行层,上面加一层过滤。
> - 写透四个底层问题。
> - 策略层开放,收敛为 Reuse Policy 和 Harness Policy 两个接口。
> - 写一节层级切分与冲突分析。

---

## 0. 一句话结论

**Team 模式 = 在现有单 Agent 上方加一层纯 API 的「过滤 + 路由」对话。**
- 下面跑的就是现有的助理对话(CLI 单 Agent,绑定能力池),不新造执行实体。
- 上面这层中枢:
  - 只调模型 API,零工具。
  - 输入是用户消息加上执行层回传的压缩摘要。
  - 输出是给用户的话,外加一个 JSON 指令块。
  - 运行时(manager)校验指令、过审批闸门,再把指令翻译成**现有的**「给某个助理对话发一条消息 / 新起一个助理对话」操作。

**关键事实:接入点在 manager 里已经现成,hub 和 node 都不用改。**
- hub 代理到设备的调用已经全部经过 manager 的 `devices.call`(`assistant/bus.go:~900-1005`)。
- 这里已有两层拦截,都按会话把 `session.send` / `session.items` 接走:
  - `logicalCall`(`assistant/logical_calls.go:117`)
  - `historyCall`(`assistant/conversation_history.go:264`)
- manager 也能直接往 hub 推 `session.items` / `session.delta` 事件:`logicalEmit` 调 `s.hub.Tell(devicewire.EventNode, …)`(`assistant/logical_events.go:167`)。
- 所以 Team 会话只要在同一处多一个 `teamCall` 分支就能接入。下面这些全部原样复用:
  - 前端流式渲染、`since_seq` 重连、历史分页
  - `message_send_state` 回执、`sent_messages` 去重

**Phase 1 定死的范围(用户已拍板,详见 §10)**
- 只针对**最顶层的主对话(Main Assistant)**:让它可以在 `single_agent` 和 `team` 两种模式间切换。
- 各项目的 Leader 和下层执行 Agent 全部不动。
- 实现方式是**「Main 前台(MainFront)+ Main 执行层」**:
  - `cfg.Main` 指针仍然指向原来的 CLI Main。这个 id 在 assistant 里有 234 处引用,督办、卡片、渠道、交接、compact 都靠它,所以它降级为执行层后原样运转。
  - 新增 `MainFront`(纯 API 中枢)。在 team 模式下,Persona tab 打开的是 MainFront。
- 冲突分析见 §6。

---

## 1. 现有能力盘点

### 1.1 API 直连模型底座

| 能力 | 现状 | 位置 |
|---|---|---|
| API 池 `kind:"api"` | 有。不选机器,按候选顺序取 spec(provider / launcher、model、effort) | `proto/execpool.go:19-101`;`modules/execution-pools/resolve.go:459-489` |
| 池 → 客户端 | 有。`apiPoolClient` 依次跳过三类候选:未配置的、`Held` 的、熔断打开的 | `assistant/purpose_pools.go:173-210` |
| 凭据 | 有。launcher 的 sealed key 存在库里,用 `secretkey.Box` 解封,不落盘;另有 `APIKeyFile` 回退 | `assistant/models_resolve.go:320-430`;`launcher_secrets.go:84` |
| 三种协议 | 有。Anthropic Messages、OpenAI Responses、Chat Completions | `ai/ai.go:419,826`;`ai/completions.go:23` |
| 流式 | **只做了一半**。请求总是 `stream:true`,也会解析 SSE,但增量只在内部拼成整段 `Reply` 再返回,**没有 delta 回调** | `ai/ai.go:664`;`ai/sse.go:17`;`ai/completions.go:393` |
| 多轮 | 有,但只支持纯文本 `[]Message{Role, Content}` | `ai/ai.go:193-219` |
| 结构化 JSON | 只在提示词层面。做法是 `FirstObject` 抽 JSON、`validateSchema` 校验、失败追问一轮纠正;没用上游的 `response_format` / `json_schema` | `ai/ai.go:988,1034`;`assistant/model_rpc.go:189,256,272` |
| 工具调用 | 无(生产代码没有 tools 循环;`modeleval/runner.go` 只用于测试) | — |
| 用量、熔断、回退 | 有。`countedClientWithHealth` 记 `model_usage`;`resolvePurposeClient` 负责熔断和回退 | `assistant/model_usage.go:38`;`assistant/purpose_circuit.go:682` |
| 用途绑池 | 有。`apiPoolPurpose` 覆盖 kb / translate;`triagePoolPurpose` 覆盖 inbox.triage / agent.delegate;`assistant.main` 被 `nodePoolPurpose` 限定为只能绑 node 池 | `assistant/purpose_pools.go:29-49` |
| 主对话走 API | **不存在**。`assistant.main` 一定启动 CLI;hub 也拒绝 API 池开会话 | `hub/http.go:1241`;`models_edit.go:171` |

**还缺什么**
1. `ai.Request` 加 `OnDelta func(text string)` 回调。三种协议的 stream reader 各加一行回调,估计 60–100 行。
2. 新增用途 `assistant.team`,只能绑 API 池(走 `apiPoolPurpose` 那套)。
3. 交互场景的超时:默认 60 秒;交互调用用 ctx deadline 覆盖就够,不用改 `limit.go`。
4. 原生 structured output 不是必需的。Phase 1 用尾部指令块加现有校验和纠正就够(见 §3)。

### 1.2 主对话收发链路(single_agent 现状)

```
App POST /api/v1/sessions/{mid}/{sid}/messages  (client_msg_id)
 → hub.sendMessage (hub/send.go:141)
     去重 flight、message_send_state=processing、sent_messages
 → assistantSend → bus 调 assistant.send_params(manager 补 launcher/model/handoff)
 → deliverOnce m.call("session.send") (hub/send.go:634)
     经 manager devices.call:conversationParamsAvailable / logicalCall / historyCall
 → node assistantSend → Claude Code -p stream-json
 ← node 发出 session.delta / session.live / session.items(JSONL tail)
 ← hub Machine.onEvent (hub/machine.go:824-916) → WS 帧 items / delta / live
 ← manager 由 fleet_sessions 的 working→idle 推断回合结束 → Service.TurnEnded (assistant/service.go:1543)
```

- 持久化:
  - 消息正文以 CLI 的 JSONL 为准。
  - manager 另存一份持久历史 `conversation_histories` / `conversation_items`,含 seq、position、payload、complete(`db/conversation_history.go`)。
  - 发送回执记在 `sent_messages`。
- 重连:
  - 全局事件用 `event_seq` 重放(`hub/eventlog.go:228`)。
  - 会话内容用 `subscribe since_seq` 走 `sendBacklog`(`hub/http.go:2581,2695`),再补一次 `sendLiveText`。
- 压缩:
  - CLI 自己会自动 compact。
  - node 空闲时 compact。
  - manager 有 `main_auto_compact`。
  - Main 滚动交接时有 `handoffForAgent` / `renderHandoff`。
- 逻辑会话层(已在 core):
  - `logical_conversations` / `conversation_segments` / `conversation_inputs` / `conversation_execution_leases` / `conversation_switches` 这几张表,已经把「用户看到的会话」和「物理执行段」解耦(`assistant/logical_switch.go`)。

### 1.3 委派、审批、督办

- `task_plan`:
  - 描述在 `prompts/mcp/agents/task_plan.md`,入口 `assistant/tasks_plan.go:38`,执行 `tasks_start.go:41`。
  - 自带复用语义:`todo_id`→`ReuseTodo`、`continues`、`distinct_from`,判重在 `checkDispatchReuse`(`assistant/dispatch_reuse.go:27-220`)。
  - 自带 workspace 模式:new / none / scratch / existing / backend / container(`assistant/tasks_workspace.go`)。
  - 自带 `pool`、`machine`、`placement_constraints.require_hub`、`readonly`、`permission`。
- 确定性操作:
  - todo CRUD(`todo_tools.go`)
  - `notify_user`(`tools.go:325`)
  - `ask_user` → `s.ask(ix)`,阻塞直到卡片被回答(`tools.go:1853`)
  - `report_to_supervisor`(`agent_control.go:~1100`)
  - `tree_report`
- 审批卡:
  - `s.ask(proto.Interaction)` 是卡片核心。
  - prepared mutation 的结构是 `approval.Operation{Apply, Discard…}` 加 `approval_journal.go` 持久化。
  - 对外发送有 `confirmOutbound`(`health.go:375`);Plan Start 卡分 `plan_money` / `plan_outward` / `plan_irreversible`(`card_layers.go`)。
- 督办回传:
  - 流程是 `superviseSignal` → outbox → `deliverDigest`(`supervise_digest.go:460`)→ 渲染成一条 supervision message 发给「督办会话」。
  - 信号种类有 review / idle / stalled / needs_you / parked_due …(`supervise_signals.go:21+`)。
  - **这就是现成的「压缩回传」通道,但接收方必须是一个有工具的 CLI 会话**(它要靠 `task_review` / `interaction_answer` / `task_plan` 来响应)。
- 能力池:
  - `member_mode: explicit` + `machines: [<hub 机器 id>]` + `max_concurrent_tasks: 1` 可以组出部署池。
  - **注意:`"local"` 不是别名**。hub 机器的 id 默认是短主机名(`hub/config.go:233`);也可以用 `placement_constraints.require_hub`(`assistantwire/placement.go:69`)。

---

## 2. 双模式:`single_agent` 与 `team` 的最小解耦边界

| 维度 | single_agent(不改) | team(新增) | 共享底座 |
|---|---|---|---|
| 配置 | `assistant.main` 用途绑 node 池 / launcher | 新增用途 `assistant.team`,只能绑 API 池;新增设置 `assistant.team.enabled`、`reuse_policy`、`harness_policy` | 能力池、launcher 凭据 |
| 会话身份 | Main / 助理会话,物理 (machine, session) | Team 会话:hub 机器 id 加 `team-<uuid>`,登记在 `team_conversations`;**创建时定型,不能原地改类型** | 会话 id 格式、侧边栏行 |
| 历史 | CLI JSONL 为准,manager 镜像到 `conversation_items` | 以 `conversation_items` 为唯一真相(complete 标志表示流式中途) | 同一张 `conversation_items`,同一种 `conversationlog.Item` 格式,前端一套渲染 |
| 入口路由 | `devices.call` 原路径 | `devices.call` 里新增 `teamCall`,判断条件:session 在 `team_conversations` 里就接走 `session.send` / `session.items` / `session.item` / `session.live`;否则返回 `handled=false`,走原路径 | hub `sendMessage`、回执、`sent_messages`、WS 帧 |
| 流式 | node 发 `session.delta` | manager 调 `hub.Tell(EventNode{session.delta / items / live})`,写法同 `logicalEmit` | hub fan-out、`rememberLiveText` |
| UI | 不变 | 「新建对话」多一个类型选项「团队模式」;设置里有开关和默认类型;Team 会话下面折叠显示它的执行层会话 | 聊天视图、卡片栈 |

**零破坏的保证**
1. `teamCall` 只认 `team_conversations` 里登记的 id;其余请求完全走原路径。
2. 不改 `assistant.main` 的含义和 Main 指针。
3. 功能开关默认关。
4. 不碰 hub 路由,所以 `hub/architecture_guard_test.go` 不受影响。

---

## 3. JSON 控制协议(极简草案)

### 3.1 输出格式:正文在前,指令块在后

中枢每一轮的输出 = 自然语言正文 +(可选)**最后一个**指令块:

```
好的，我让研发执行层先查一下 API 池的流式能力，查完告诉你。
<persona-control>{"v":1,"directives":[ ... ]}</persona-control>
```

- **流式过滤**:在 delta 回调里做一个小状态机。
  - 遇到 `<` 时,如果它可能是 `<persona-control` 的前缀,就先暂存,不往外发。
  - 确认是开标签后,后面的内容全部不再下发。
  - 回合结束后截掉指令块,只把正文落成 assistant item。原始 JSON 永远不会推给客户端。
- **选这种格式的理由**:三种协议都通用;不依赖 tools 或 response_format;中枢仍然是「零工具」。
- **兜底**:指令块缺失或解析失败时,不执行任何指令,只发正文。
  - 如果确实检测到了开标签但 JSON 坏了,走一次纠正追问,复用 `model_rpc.go` 的 `validateSchema` 加纠正那套。
  - 纠正仍然失败,就记一条 `directive_error`,并在会话里显示「这次没能安排任务」。

### 3.2 Schema

```jsonc
{
  "v": 1,
  "directives": [                       // 0..4 条;单轮可以多委派
    {
      "id": "d1",                       // 本轮内唯一;运行时把 (conversation, turn_seq, id) 当幂等键
      "op": "delegate",                 // delegate | ask_user | cancel | todo
      "route": "persona-core/api-hub",  // 路由键(语义 slug)。复用与否由 ReusePolicy 决定,模型不决定
      "reuse": "auto",                  // auto(默认) | new | <route_id>   只是提示,策略可以否决
      "brief": "只读调研……，结论压缩回传",
      "intent": "readonly",             // readonly | write | ops | chat   交给 HarnessPolicy 使用
      "project": "persona",             // 可选:项目 id 或名字 → 仓库 / 目录绑定
      "todo_id": "todo_…"               // 可选:挂到某个已有待办
    },
    { "id": "d2", "op": "ask_user", "question": "…", "options": ["A","B"] },
    { "id": "d3", "op": "cancel",   "route": "persona-core/api-hub" },
    { "id": "d4", "op": "todo",     "action": "create|update|close", "fields": { } }
  ]
}
```

- **不设 `status` / `query` 指令**:每一轮运行时都会把状态快照注入上下文(见 §4.1),中枢不用来回查。
- **审批不由模型声明**:运行时根据 `op`、`intent` 和 Harness 结果分级:
  - `auto`:readonly / chat、复用已有会话、todo 增改。
  - `confirm`,运行时用 `s.ask(proto.Interaction)` 弹卡,卡片沿用 `plan_*` 风格:
    - `intent=ops`
    - write 但目录不是隔离 worktree
    - 新起会话会占用付费池
    - 涉及对外发送 / 重启 / 删除
  - `deny`:schema 不通过、引用的 route / todo 不属于本会话。
- **确定性执行**:每条指令落进 `team_directives` 后才执行,执行时一律翻译成现有能力:

| op | 运行时动作(复用的现有实现) |
|---|---|
| delegate,复用 | 往执行层会话发消息:`client_msg_id = directive 幂等键`,走 manager 现有的 `assistant.send` / `conversation_inputs` 路径,利用现有去重 |
| delegate,新起 | 新开一个助理会话(现有 conversation start,带 pool / cwd / permission;Harness 见 §5),首条消息 = brief + 回传约定 |
| ask_user | `s.ask(ix)`。卡片回答后作为一条 `user_answer` item 进入 Team 会话,并触发下一轮 |
| cancel | 对执行层会话调现有的 stop / interrupt |
| todo | 现有 todo_create / update / close 的内部函数(不走 MCP) |

---

## 4. 四个底层工程问题

### 4.1 持久化结构

**复用的表**

| 内容 | 存在哪里 |
|---|---|
| Team 会话的多轮历史(user / assistant 正文、digest、answer、directive 摘要卡) | `conversation_histories` / `conversation_items`,key 为 (hub 机器 id, `team-…`)。`complete=false` 表示流式中途;seq 单调递增,因此 `since_seq` 重连可以完整回放 |
| 发送回执 | `sent_messages`(hub 原样处理) |
| 执行层会话本身 | 现有助理会话 / 逻辑会话表,完全不变 |
| 执行层派出去的 worker | 现有 `todos` / `todo_agents` / `task_links` / `session_tree_*`,不变 |

**新增一个 manager 迁移,三张小表**

```sql
CREATE TABLE team_conversations (
  id text PRIMARY KEY,                -- 'team-<uuid>',同时作为 session_id
  machine_id text NOT NULL,           -- hub 机器 id(承载身份)
  title text NOT NULL DEFAULT '',
  api_pool text NOT NULL DEFAULT '',  -- 为空时用 assistant.team 用途绑定的池
  summary text NOT NULL DEFAULT '',   -- 滚动摘要
  summary_through_seq integer NOT NULL DEFAULT 0,
  policy jsonb NOT NULL DEFAULT '{}', -- {"reuse":"default","harness":"default"}(实验分组)
  created_at timestamptz NOT NULL, archived_at timestamptz
);
CREATE TABLE team_routes (            -- 中枢 ↔ 执行层单 Agent 的绑定
  id text PRIMARY KEY,
  conversation text NOT NULL REFERENCES team_conversations ON DELETE CASCADE,
  route_key text NOT NULL,            -- 语义键:'persona-core/api-hub'、'project:persona'
  exec_machine text NOT NULL, exec_session text NOT NULL,  -- 逻辑会话 id(跨物理段切换也稳定)
  todo_id text, project_id text,
  harness jsonb NOT NULL,             -- 拉起时的 pool / launcher / model / machine / cwd / workspace / readonly
  state text NOT NULL CHECK (state IN ('starting','busy','idle','closed','broken')),
  last_digest_seq integer NOT NULL DEFAULT 0,   -- 已回传到执行层的哪一处
  created_at timestamptz NOT NULL, last_used_at timestamptz NOT NULL,
  UNIQUE (exec_machine, exec_session)           -- 一个执行会话只属于一个中枢,防止串台
);
CREATE INDEX ON team_routes (conversation, route_key) WHERE state <> 'closed';
CREATE TABLE team_directives (        -- 指令账本 = 重启恢复与审计
  conversation text NOT NULL REFERENCES team_conversations ON DELETE CASCADE,
  turn_seq integer NOT NULL, directive_id text NOT NULL,
  op text NOT NULL, payload jsonb NOT NULL,
  decision jsonb NOT NULL DEFAULT '{}',  -- ReusePolicy / HarnessPolicy 的输入摘要与输出(供实验评估)
  route_id text,
  state text NOT NULL CHECK (state IN ('proposed','awaiting_approval','dispatching','dispatched','settled','rejected','failed')),
  error text NOT NULL DEFAULT '', created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL,
  PRIMARY KEY (conversation, turn_seq, directive_id)
);
```

**每轮中枢上下文的组装方式(上下文永远轻量)**
- system:`prompts/assistant/team_hub.md`,按 en / zh-Hans / ja 出 golden。
- 加上 `summary`。
- 加上状态快照,内容来自 `team_routes` 中未关闭的路由(route_key、state、最近一条 digest 的一行)、未完成的 directive、相关 todo 的标题和状态。
- 加上 `summary_through_seq` 之后的最近 N 条 item。
- 超过预算时:用 `ai.Client`(kb 类用途)把较早的 item 压进 `summary`,同时推进 `summary_through_seq`。不需要 CLI compact。

**重启恢复与重连**
- 中枢回合跑到一半时重启:
  - 已经写下的 assistant item 保持 `complete=false`。
  - 启动扫描时把它标成中断(不自动重跑,避免重复委派),并给用户一个「重试」入口。
- `dispatching` 状态的指令:
  - 按幂等键(`client_msg_id`)查 `conversation_inputs` / `sent_messages`,判断消息到底发出去没有。
  - 发出去了就补记成 `dispatched`;没发出去就重发。重发天然幂等。
- `awaiting_approval`:卡片本身由现有 `approval_journal` 持久化,重启后照常可以作答。
- 重连:
  - 内容走 `session.items since_seq`,由 `teamCall` 从 `conversation_items` 读出。
  - live 文本走 `session.delta`,hub 的 `rememberLiveText` 原样缓存。

### 4.2 路由复用机制(如何定位既有执行层,不串台)

- 定位键按优先级依次是:
  1. 显式 `route_id`
  2. (`conversation`, `route_key`)
  3. `todo_id`,对应 `team_routes.todo_id`,或者 todo 的 `todo_agents` 里属于本中枢的会话
  4. `project`
- 防串台靠三点:
  - `team_routes.UNIQUE(exec_machine, exec_session)`。
  - 查找时永远限定在 `conversation` 范围内。
  - 执行层会话记录 `origin = team-…`,并且在侧边栏里挂在 Team 会话下面。
- 防重复建会话:
  - 同一个 (conversation, route_key) 正在 `starting` 时,后到的指令排队等它,不再新起。
  - 新起动作本身用 directive 幂等键做 `client_msg_id`。
  - 再加一层:沿用 `checkDispatchReuse` 的同题判重思路,作为默认策略的一部分。
- 绑定 todo 的委派:让执行层会话自己去用 `task_plan` 的 `todo_id` / `continues`。中枢层不重复实现 task_plan 那套复用逻辑。

### 4.3 何时复用 vs 何时新起:ReusePolicy(开放接口 + 默认实现)

```go
type ReusePolicy interface {
    Decide(ctx context.Context, in ReuseInput) ReuseDecision
}
type ReuseInput struct {
    Directive  Directive        // route_key / reuse 提示 / intent / project / todo
    Candidates []RouteSnapshot  // 本会话的 team_routes,加上实时信息:state、busy、archived、ctx 用量、pool、machine、harness
}
type ReuseDecision struct {
    Kind    string // "reuse" | "queue" | "new"
    RouteID string
    Reason  string // 写入 team_directives.decision
}
```

**默认实现 `default`,依次判断,命中即停**
1. `reuse=<route_id>`,而且该路由属于本会话、不是 closed 或 broken:busy 就 `queue`,否则 `reuse`。
2. `reuse=new` → `new`。
3. 用同一个 route_key(或同一个 todo_id)找到候选,再看:
   - `closed`、`broken`、已归档、上下文用量 ≥ 80%,或者候选 harness 与本次 HarnessPolicy 预判的 pool / machine / workspace 形态不兼容(例如 readonly 会话接不了 write 任务)→ `new`;
   - `busy` → `queue`(等它回合结束后自动投递);
   - 否则 → `reuse`。
4. 没有候选 → `new`。

实验的做法:在 `team_conversations.policy` 里写策略名,运行时按名字从注册表取实现。`decision` 全部落账,方便离线回放比较不同策略。

### 4.4 新起时的运行载体与 `cwd`:HarnessPolicy(开放接口 + 默认实现)

```go
type HarnessPolicy interface {
    Resolve(ctx context.Context, in HarnessInput) (Harness, error)
}
type Harness struct {
    Pool, Launcher, Model, Effort, Machine string
    Cwd       string
    Workspace string // none | existing | new(worktree) | scratch
    Branch    string
    Readonly  bool
    Permission string
    Approval  string // auto | confirm(交给审批闸门)
}
```

**默认实现**:全部复用现有解析,不新写选择逻辑。
- 池和机器:`resolveExecutionPool`(`modules/execution-pools/resolve.go`),`MachineDirs` 会给出 `ResolvedCwd`。
- 工作区:`resolveTaskWorkspace`(`assistant/tasks_workspace.go:221`),外加项目仓库绑定(`todo_repository_sets`、`repositorywire`、项目 `machine_dirs`)。

按 `intent` 分三种:

| intent | pool | cwd / workspace | 权限 | 审批 |
|---|---|---|---|---|
| readonly / chat | `assistant.main` 用途绑的池 | 有 `project` 时用项目 `machine_dirs[machine]`,`workspace=existing`;否则用助理默认工作目录(`scratch`) | readonly | auto |
| write | 项目默认池 | 项目仓库 + `workspace=new`(隔离 worktree,分支名沿用 `workspacenaming`) | 正常 | auto(隔离 worktree);非隔离时 confirm |
| ops | 部署池:`member_mode: explicit`、`machines: [<hub 机器 id>]`、`max_concurrent_tasks: 1`(或 `require_hub`) | 部署目录取项目 `machine_dirs[hub]` | 正常 | **confirm** |

- 执行层本身是完整的单 Agent,碰到大任务可以自己再用 `task_plan` 派隔离 worker。**不加任何「禁止二次委派」的封禁**,这条按用户决定,不再区分一次性型和可委派型。

### 4.5 压缩回传管道(核心管道,实现可替换)

- 触发点:在 `Service.TurnEnded`(`assistant/service.go:1543`)里加一个钩子。会话命中 `team_routes` 时就执行回传。
- 回传内容:
  - 由 `Digest(route, lastAssistantText, todoState, links) → DigestItem` 生成。
  - 默认取执行层最后一条回复,剪到约 1.5k 字,再加状态(done / 需要你 / 失败)和产物链接(PR、todo)。
  - 生成后写成一条 `digest` item 追加到 Team 会话,并推进 `last_digest_seq`。
- 唤醒中枢:合并 3–5 秒内到达的多条 digest 后,才触发一轮中枢回合。这和 supervise digest 的合批思路一样。
- 执行层的问题卡和权限卡:仍然进全局卡片栈,用户直接回答。Team 会话里只插一条轻量提示「研发执行层在等你回答」。

---

## 5. 主要改动面估计(Phase 1)

| 区域 | 改动 | 预估行数(含测试) |
|---|---|---|
| `ai/` | 给 `Request` 加 `OnDelta`,三种协议各回调一次 | 150 |
| `assistant/team/`(新包,用 `new_domain_slice` 生成,声明 `//persona:layer`) | 会话和路由的值对象、指令解析与校验、流式过滤、Reuse / Harness / Digest 接口和默认实现 | 1200 |
| `assistant/team_*.go`(适配层) | `teamCall` 接入 `devices.call`、回合执行、`TurnEnded` 钩子、恢复扫描、用途 `assistant.team` | 700 |
| `db/` 和 migration | 三张表加 store | 350 |
| `prompts/assistant/team_hub.md` 和 schema | 加 en / zh-Hans / ja golden | 200 |
| web | 新建对话类型、设置开关、digest 卡、执行层会话折叠显示,加 i18n 三语 | 400 |
| 合计 | | 约 3k 行;hub / node / iOS 零改动 |

---

## 6. 层级切分对照与现有功能冲突分析

**根本约束**:现有的督办、卡片、接单链路,都默认「督办会话」是一个**有工具的 CLI 会话**。
- 它收到 supervision message 后,要用 `task_review`、`interaction_answer`、`ask_escalate`、`task_plan` 来响应。
- 依据:`supervise_digest.go:460`、`tools_apps.go:322-544`、`transcript/fold_supervision.go:110`。
- 所以**纯 API 层(零工具)不能直接坐在督办者的位置上**。一旦坐上去,这些信号都得翻译成 JSON 指令,冲突面会暴增。

### 6.1 选项 1:只切顶层(Team 中枢在上,下面是现有单 Agent / Leader)

| 现有功能 | 冲突 | 化解办法 |
|---|---|---|
| 督办信号:review / idle / stalled / parked_due / needs_you… | **无**。worker 的督办者是派出它的执行层会话或 Leader,信号照旧发给它们 | 中枢只看执行层回合结束时的 digest |
| 内部卡片:agent_question / interaction_answer / ask_escalate | **无**。执行层照常代答,`ask_escalate` 照常升级到用户卡片栈 | Team 会话只插提示;后续可以加 `card` digest |
| 项目 → 方向 → Issue,以及 `projectIntakeLoop`(在 `feat/project-direction-intake`,还没进 core) | **无**。接单巡检仍然唤醒 Leader | 中枢委派到项目时,route_key=`project:<id>` 直接映射到该项目的**现有 Leader 会话**(复用,不新起) |
| 会话树和侧边栏 | 小。需要把执行层会话挂到 Team 会话下面 | 执行层会话记录 `origin`;侧边栏按 origin 折叠。`session_tree_nodes` 不用改 |
| 模式切换 | 小 | 见 6.3 |

### 6.2 选项 2:Leader 也变成纯 API,执行下沉到方向 / 待办层的非持久执行

| 现有功能 | 冲突 | 化解成本 |
|---|---|---|
| 督办信号 | **大**。`deliverDigest` 的接收方是 Leader 会话,`leaderDirectionID` / `targetConversation` 都假设它是 CLI | 二十多种信号都要翻译成 JSON 指令,或者另起一个 CLI 督办者。等于重写 supervise |
| 内部卡片 | **大**。`answerApprovalCard` 只允许「督办该任务的会话」代答,纯 API 的 Leader 没法调 `interaction_answer` | 只能新增 `answer_card` 指令,同时重做 owner-only 校验 |
| 方向接单 | **大**。巡检提示要求 Leader 去「file、assess、delegate through task_plan」 | 接单要改成 JSON 指令驱动;`project_intake_wakes` 的投递对象也要变 |
| 会话树 | 中。Leader 的 tree 节点、handover、hibernate 都假设它是 CLI | 需要虚拟节点 |
| 「非持久执行层」 | 中。现有 worker 本来就是按 todo 起的会话,结束后 park 或归档 | 这部分已经存在,不需要专门造 |

**结论**:选项 2 和现有核心功能正面冲突,而它的收益(Leader 上下文轻量)可以用另一种做法拿到:**保持 Leader 是 CLI,在它前面再套一层同样的过滤层**,也就是 Phase 3 的「主管前台」。这与「单 Agent 变执行层,上面加过滤」是同一个模式的复用。

### 6.3 `single_agent` ↔ `team` 切换的平滑兼容

- **不做原地转换**。Team 是一个新会话。现有 Main、开放待办和在跑的 Agent 都留在原来的督办者名下,一律不动。
- **收编**:新建 Team 会话时,可以选择把现有 Main(或任意一个助理会话)登记成一条路由,`route_key=main`。
  - 只是往 `team_routes` 插一行。
  - 此后中枢的委派会复用这个 Main 会话,Main 原有的待办、督办都还在它自己手里。
  - 这样就做到了「切到 Team 后,原来的单 Agent 成为下面的执行层」,而且**零数据迁移**。
- **切回**:用户直接打开被收编的那个会话继续对话即可;Team 会话可以归档。两边不互相锁定。
- 后续(Phase 3)可以用 `conversation_switches` 的机制,把同一个逻辑会话在 CLI 段和 team 段之间切换,实现历史连续。Phase 1 不做。

### 6.4 推荐的实验切入点(用户已确认,具体见 §10)

**选项 1 的最小版本,对象就是 Main Assistant**:
- 用 `main_mode` 开关切换。
- team 模式下,Persona tab = MainFront(纯 API);原 CLI Main 成为固定路由 `main` 的执行层。
- 项目委派复用现有 Leader 会话(`project:<id>`)。
- 督办、卡片、接单、会话树全部不动。
- 前面 §2 和 §6.3 里写的「独立 Team 会话」形态,作为 Phase 2 的扩展(多个前台会话)。

---

## 7. 与既有分支的取舍

| 分支 / 代码 | 规模 | 建议 |
|---|---|---|
| `feat/isomorphic-roles-permissions`(`rolecap` 包 + `assistant/role_policy.go` + node `--tools` 收窄) | 约 2.5k 行,39 个文件 | **不并入 core**。Team 中枢没有工具,天然不需要角色矩阵;执行层的边界由 HarnessPolicy 管(pool、workspace、readonly、permission)。如果以后需要角色,也只保留「preset → Harness 默认值」这个映射 |
| `feat/role-deployer-local`(deployer preset + MachineBound) | 在上一个分支基础上再加约 0.9k 行 | **废弃**。改成一个部署池(explicit + hub 机器 + max 1),加上 `intent=ops` 走 confirm |
| core 上已有的收窄代码:`node/inbox_readonly_bash.go` 3966 行、`inbox_policy.go`、`tool_visibility.go`、`dispatch_guard.go` | 很大 | 保留,服务 single_agent。**Team 模式不依赖它们,也不再扩展它们** |
| `feat/project-direction-intake` / `-board-ui` | 2.6k / 4.3k 行 | 与 Team 正交,可以各自合入。Team 通过 `project:<id>` 路由复用 Leader |

---

## 8. 分阶段路线

**Phase 0(约 1 天,只做验证)**:在测试里做一个 spike,确认三件事:
1. `teamCall` 能在 `devices.call` 里接走 `session.send` / `session.items`。
2. 用 `hub.Tell` 推的 `session.delta` / `items` 能被 web 正常渲染。
3. `conversation_items` 可以充当唯一历史源。

**Phase 1(最小闭环)**:**以 §10 为准**,对象是 Main Assistant 的前台化。下面这份清单是通用版本,其中「独立 Team 会话、新起执行层」这两项默认关闭。
1. `ai.OnDelta`,以及用途 `assistant.team`。
2. 三张表的迁移和 store。
3. `teamCall`、回合执行、流式过滤、指令解析与校验(`delegate` / `ask_user` 两种)。
4. ReusePolicy、HarnessPolicy、Digest 三者的默认实现,以及按名字注册的机制。
5. `TurnEnded` 回传、合批唤醒、恢复扫描。
6. 审批闸门:`auto` / `confirm`,用 `s.ask`。
7. web:新建 Team 会话、digest 卡、执行层折叠显示、设置开关;i18n 三语。
8. 验收标准:
   - 一轮对话能做到「委派只读调研 → 回传 → 中枢总结」;
   - 重启后能恢复;
   - 重连能完整回放;
   - single_agent 的回归测试全绿。

**Phase 2(扩展)**
- 增加 `cancel` / `todo` 指令;支持 ops 部署池,并接上审批卡分级。
- 实验支持:策略做 A/B 分组;离线回放 `team_directives` 来评估策略。
- 指令输出可选改用原生 structured output。
- iOS / Android 的 Team 会话入口。
- 执行层并行委派,以及 queue 的投递。

**Phase 3(可选)**
- 主管前台:在 Leader 前面套同一层过滤。
- 用 `conversation_switches` 让一个逻辑会话在 CLI 段和 team 段之间切换。
- Main 可以设为 Team。

---

## 9. 风险与待确认

1. 侧边栏和会话列表的行从哪里来:Team 会话需要一行。要确认 `logicalDevices`(会话列表投影)能不能直接注入一个由 manager 合成的行,还是要给 hub 的 session list 加一个 manager 来源。Phase 0 要验证这一点;如果需要动 hub,就违反「hub 只是通信中心」的边界,要另想办法。
2. `conversation_items` 的 payload 上限是 64KB / 条,digest 必须剪短。
3. 每个 Team 会话都需要一个 machine_id:用 hub 机器 id。要确认 hub 离线判定和 `historyMachineOffline` 不会误伤。
4. 尾部指令块方案依赖模型遵守格式:提示词要配 golden 和评测(`assistant/modeleval`)。
5. 合规要求:新增的服务端包要遵守 domain 严格规则(值对象、`Accept` / `Wire`、`outcome.Of`);提示词三语 golden 只能减不能增;PR 不涉及 `schema/core-paths.txt` 里的 core 路径(`assistant/kernel` 不动)。

---

## 10. Phase 1 最小落地范围(定稿):Main Assistant 支持切换到纯 API 中枢

> 本节优先级高于 §2、§6.3 中「独立 Team 会话」的写法,那部分顺延到 Phase 2。
> Phase 1 的对象只有最顶层的主对话。Leader、执行 Agent、督办、方向接单、卡片审核全部不动。

### 10.1 核心形态:前台 + 执行层,Main 指针不动

```
用户(Persona tab) ──► MainFront  [纯 API · 零工具 · 吃 digest · 吐正文和指令块]
                         │ 指令(由运行时解析,经过审批闸门、ReusePolicy、HarnessPolicy)
                         ├─► route "main"           → 当前 cfg.Main(原 CLI Main,现在是执行层;督办、卡片、渠道照旧)
                         ├─► route "project:<id>"   → 该项目现有的 Leader 会话(只复用,不新起)
                         └─► route 其他 / new        → 新起一个助理会话(Harness 决定;Phase 1 默认关闭,策略打开后才可用)
     ◄── digest ◄── TurnEnded(执行层每一个回合结束,包括被督办信号唤醒的回合)
```

- **为什么不把 `cfg.Main` 改成指向 API 会话**:
  - 有 234 处引用 `cfg.Main`,包括督办 digest 的默认接收方、问题卡和代答路由、渠道、`main_auto_compact`、`main_handover`、`leaderDirectionID` 等。
  - 这些地方全都假设 Main 是一个有工具的 CLI 会话。
  - 指针保持不动,这些链路就零改动;它们产生的 Main 回合输出,经过 digest 由前台转述给用户。这正是「上面加一层过滤」的意思。
- **路由 `main` 是符号路由**:派发时才解析成当时的 `cfg.Main`。因此 Main 滚动(`newMain` / `clearMain`,`assistant/start.go:1007,1058`)之后会自动跟到新的 Main,不需要重绑。
- **hub 零改动**:
  - MainFront 不是 hub 认定的 `isMainOn` 会话(`hub/assistant_profile.go:191`),所以它的发送走普通的 `deliverOnce` → manager `devices.call`,再由 `teamCall` 接走。
  - 原 Main 的 `assistant.send_params` 链路保持不变。

### 10.2 配置与切换

- `Settings` 里新增三个字段:
  - `MainMode`:`single_agent`(默认)| `team`
  - `MainFront`:前台会话 id
  - `Team{ApiPool, ReusePolicy, HarnessPolicy}`
- 用途 `assistant.team` 只能绑 API 池(并入 `purpose_pools.go` 的 `apiPoolPurpose` 判定)。
- 切到 team:
  - 如果 `MainFront` 为空,就新建一行 `team_conversations`(role=`main_front`)。
  - 插入固定路由 `main`(符号路由)。
  - 设置 `MainMode=team`。
  - 不迁移任何数据;不打断在跑的回合、开放待办和督办关系(它们的 supervisor 仍然是原 Main 或 Leader 的 id)。
- 切回 single_agent:
  - 只把 `MainMode` 改回去,Persona tab 打开原 Main。
  - 原 Main 的历史里能看到前台转来的委派消息(带「来自 Persona 前台」标记),上下文是连续的。
  - MainFront 的历史保留,下次切回 team 时继续使用。
- 客户端:
  - profile 下发 `main_mode` 和 `main_front`。
  - web 的 Persona tab 按 `main_mode` 决定打开哪个会话,另加一个设置开关。
  - **iOS 和 Android 在 Phase 1 不改**:它们仍然打开原 Main,看到的就是执行层的真实对话。功能完整,只是没有过滤。
  - 侧边栏:team 模式下原 Main 显示为「Persona 执行层」,折叠在前台下面。

### 10.3 持久化(按 §4.1 收窄)

- `team_conversations`:Phase 1 只有一行(role=`main_front`)。
- `team_routes`:
  - 固定的 `main`(exec_session=`@main`,符号)。
  - `project:<id>`,首次委派时解析到该项目的 Leader 会话后写入。
  - 也是符号路由:始终跟随项目当前的 Leader。
- `team_directives`:指令账本,规则同 §4.1。
- 历史:放在 `conversation_items` 里,key 为 (hub 机器 id, MainFront id),item 有 user / assistant / digest / notice 几类。
- 流式与回放:
  - `teamCall` 处理 `session.send` / `session.items` / `session.item`。
  - `hub.Tell` 推送 `session.delta` / `items` / `live`。
  - `since_seq` 用来完整回放。
- 前台上下文由几部分拼成:
  - system
  - 滚动 summary
  - 状态快照,三项内容:
    - 路由状态
    - 原 Main 最近的 digest
    - 本人督办下的开放 todo 标题和状态,数据来自现有 todo 读接口
  - 最近 N 条 item。

### 10.4 Phase 1 的 JSON 协议子集

- 只开放 `delegate` 和 `ask_user` 两种指令。
  - `cancel` 和 `todo` 放到 Phase 2。
  - 前台想建待办,就委派给 `main`,让原 Main 用现有工具去建。
- `delegate.route` 只能取三种值:
  - `main`
  - `project:<id>`
  - 其他值:只有 HarnessPolicy 启用时才接受,默认拒绝。
- 审批:
  - 委派到 `main` 或 Leader 时一律 `auto`,因为执行层自己的督办、权限和卡片体系仍然生效。
  - `new` 路由按 Harness 结果分级(§3.2)。

### 10.5 开放策略接口在 Phase 1 的默认值

- **ReusePolicy `default-main`**:
  - 显式路由按 §4.3 处理。
  - `project:*` 一律复用对应的 Leader;Leader 不存在时拒绝,并告诉用户先建项目。
  - 其余情况全部交给 `main`。
  - 目标会话 busy 时 `queue`。复用现有 `conversation_inputs` 的排队机制:发给忙碌的会话,本来就会自动排队。
- **HarnessPolicy `off`**:Phase 1 默认不新起执行层。
  - 这个接口和注册表在 Phase 1 就实现,并配一个 `default`(规则同 §4.4)用于实验开关。
  - 打开后,`new` 路由就能按 intent 选择池、cwd 和 worktree。
- **Digest `default`**:
  - 执行层回合结束后,取最后一条回复,剪到约 1.5k 字,附上状态和链接。
  - 合并 3–5 秒内的多条 digest 后,唤醒一轮前台。
  - 原 Main 被督办信号唤醒的回合同样会回传。前台可以决定「不打扰用户」,也就是正文为空、只记账。

### 10.6 Phase 1 改动清单(拍板即可开工)

| # | 改动 | 位置 |
|---|---|---|
| 1 | `ai.Request.OnDelta` | `ai/ai.go`、`ai/completions.go` |
| 2 | `Settings.MainMode` / `MainFront` / `Team`,以及用途 `assistant.team` | `assistant/profile.go`、`models.go`、`purpose_pools.go` |
| 3 | 迁移:三张表加 store | `db/migrations/manager/`、`db/team.go` |
| 4 | 领域包:指令解析与校验、流式过滤、ReusePolicy / HarnessPolicy / Digest 接口和默认实现 | `assistant/team/`(用 `new_domain_slice` 生成) |
| 5 | 适配层:`teamCall` 接入 `devices.call`、前台回合执行、`TurnEnded` 回传、恢复扫描、切换 API | `assistant/team_*.go`、`assistant/bus.go`(约 10 行) |
| 6 | 前台提示词和 schema,加三语 golden | `prompts/assistant/team_front.md` |
| 7 | profile 下发 `main_mode` / `main_front`,Persona tab 按模式打开对应会话,设置开关,digest 卡 | `web/src/...`,i18n 三语 |
| 8 | 测试:single_agent 回归;切换来回;重启恢复;重连回放;流式不泄露 JSON;Main 滚动后路由跟随 | 各包 `_test.go` |

**规模估计约 2.5k 行;hub、node、iOS、Android 零改动。**

### 10.7 Phase 1 验收标准

1. `MainMode=single_agent` 时,行为和测试与现状逐字节一致。
2. 切到 team 后能完成一轮完整闭环:用户提需求 → 前台委派给 `main` → 原 Main 用现有工具派 worker → worker 完成 → 督办唤醒原 Main → digest 回传 → 前台用一句话告诉用户。
3. 委派 `project:<id>` 时命中现有 Leader,并且不会新起会话。
4. hub 或 manager 重启后:前台历史完整;`dispatching` 状态的指令不会重复投递;web 重连按 `since_seq` 回放无缺失。
5. 切回 single_agent 后,原 Main 的上下文连续,开放待办的督办关系不变。
