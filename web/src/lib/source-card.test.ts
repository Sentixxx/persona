import { describe, expect, it } from "vitest";
import { supervisionWords } from "./injected";
import { parseA2AMessage, parseNoticeMessage, parseRoutedCard, parseSourceCard, parseSupervisionMessage } from "./source-card";

describe("parseSourceCard", () => {
  it("parses routed internal cards across languages and strips answer syntax", () => {
    const raw = [
      "请审核这张内部卡片（agent_question）。",
      "interaction_id=scr_devbox_agy-herdr-core-t1jy_9639045d61cd kind=screen machine=devbox session_id=agy-herdr-core-t1jy",
      "",
      "调用 interaction_answer，使用下方卡片发起方的 machine 和 session_id，并在 reason 中简要说明理由。",
      '{"interaction_id":"scr_devbox_agy-herdr-core-t1jy_9639045d61cd","machine":"devbox","session_id":"agy-herdr-core-t1jy","answers":{"<question>":"<option>"},"reason":"<reason>"}',
    ].join("\n");
    expect(parseRoutedCard(raw)).toEqual({
      kind: "routed_card",
      source: "agent_question",
      supervisory: false,
      interactionId: "scr_devbox_agy-herdr-core-t1jy_9639045d61cd",
      cardKind: "screen",
      machine: "devbox",
      sessionId: "agy-herdr-core-t1jy",
    });

    const spaced = [
      "请审核这张内部卡片 (agent_question)。",
      "interaction_id=work_0001 kind=question machine=local session_id=session-01 tool=persona_triage",
      "• 需要确认执行部署并运行冒烟检查吗？（选项：继续 / 取消）",
      "调用 interaction_answer，使用下方卡片发起方的 machine 和 session_id，并在 reason 中简要说明理由。",
    ].join("\n");
    expect(parseRoutedCard(spaced)).toEqual({
      kind: "routed_card",
      source: "agent_question",
      supervisory: false,
      interactionId: "work_0001",
      cardKind: "question",
      machine: "local",
      sessionId: "session-01",
      tool: "persona_triage",
      summary: "• 需要确认执行部署并运行冒烟检查吗？（选项：继续 / 取消）",
    });
  });

  it("parses A2A messages and strips protocol instructions while keeping rich body", () => {
    const raw = [
      "Persona A2A 任务 a2a-task-0001 来自 devbox/caller-0001，状态为 submitted。",
      "这是会话间的消息。原有任务范围和用户审批要求继续有效。",
      "用任务 ID 调用 a2a_report，可以提问、报告失败或提交结果。",
      "如果当前工具没有集成 Persona MCP，用 personad tool 加相同的工具名称和 JSON 参数。",
      "如果无法调用工具，需要补充信息时以「A2A a2a-task-0001 input_required」作为最终回复的首行。",
      "",
      "请检查 **CI 构建失败** 的原因：",
      "- 确认 Go 1.27 镜像缓存",
      "- 回报失败日志",
    ].join("\n");
    expect(parseA2AMessage(raw)).toEqual({
      kind: "a2a",
      taskId: "a2a-task-0001",
      sender: "devbox/caller-0001",
      machine: "devbox",
      sessionId: "caller-0001",
      state: "submitted",
      body: "请检查 **CI 构建失败** 的原因：\n- 确认 Go 1.27 镜像缓存\n- 回报失败日志",
    });
  });

  it("parses Persona system notices (task_ended, spawn_notice, relay_refused, pr_followup, chat_reply)", () => {
    const ended = [
      "🔔 这段对话派出去的任务「修复会话树状态机」已验收，结束了：https://hub.example/todos?id=todo_42",
      "验收说明：单测全绿，已合并 PR #35",
      "（这是 Persona 的通知，不是用户发的消息。这个任务由主对话督办；这里只留一条记录，手机不会为它另外推送。）",
      "不用回应，也不要再督办它；用户在这里问起时再说结果。",
    ].join("\n");
    expect(parseNoticeMessage(ended)).toEqual({
      kind: "notice",
      variant: "task_ended",
      title: "修复会话树状态机",
      status: "已验收",
      tone: "ok",
      todoId: "todo_42",
      url: "https://hub.example/todos?id=todo_42",
      body: "验收说明：单测全绿，已合并 PR #35",
    });

    const pr = [
      "✅ 已关单任务「重构链接卡片」的交付 PR 已合并：https://github.com/nwverse/persona/pull/101",
      "任务保持已关单，不会被重开；这只是关单后的 PR 跟进信号。",
      "（这是 Persona 的通知，不是用户发的消息。不用回应，需要处理时再派任务。）",
    ].join("\n");
    expect(parseNoticeMessage(pr)).toEqual({
      kind: "notice",
      variant: "pr_followup",
      title: "重构链接卡片",
      status: "已合并",
      tone: "ok",
      url: "https://github.com/nwverse/persona/pull/101",
    });

    const refused = [
      "🔔 你用 conversation_send 发给对话「Research」（side1）的消息没有送到：那段对话拒收了它（unheard_of），不会再自动重发。",
      "消息开头：please check the build",
      "（这是 Persona 的通知，不是用户发的消息，也不是那段对话发来的；这条消息只通知这一次。）",
    ].join("\n");
    expect(parseNoticeMessage(refused)).toEqual({
      kind: "notice",
      variant: "relay_refused",
      title: "Research",
      subtitle: "那段对话拒收了它（unheard_of），不会再自动重发。",
      tone: "danger",
      conversationId: "side1",
      body: "消息开头：please check the build",
    });
  });

  it("parses supervision batches and strips model-only tool instructions", () => {
    const raw = [
      "📋 督办：你派出去的任务有 2 个要你处理",
      "（这是 Persona 的督办消息，不是用户发的。你督办自己派出和转交给你的任务；仅需用户决定时升级。）",
      "<persona-supervision level=\"triage\" />",
      "1. 任务「修复 Linux CI 构建」（todo_ci1，signal=review，链接 https://hub.example/todos?id=todo_ci1）：待逐项复核，不代表完成；在 devbox session_id=worker-ci",
      "   验收标准用 todo_get 取原文",
      "   它说：所有 Go 单测与 actionlint 均已通过。",
      "2. 任务「排查消息桥接断连」（todo_bridge2，signal=stuck）：卡住了，请现在处置；在 devbox session_id=worker-bridge",
      "   验收标准：未记录",
    ].join("\n");
    const context = '<persona-context kind="message-source" title="">\n{"kind":"supervision","relay_id":"relay-example"}\n</persona-context>';
    const wrapped = `${context}\n${raw}\n<persona-supervision-round />\n${context}`;
    expect(parseSupervisionMessage(wrapped)).toEqual(parseSupervisionMessage(raw));
    const words = supervisionWords(wrapped);
    expect(words).toContain(raw.split("\n")[0]);
    expect(words).toContain(raw.split("\n")[3]);
    expect(words).not.toMatch(/persona-context|persona-supervision|relay-example/);
    expect(words).not.toContain(raw.split("\n")[1]);
    expect(supervisionWords('Words\n<persona-supervision level="info" />\nmore')).toBe("Words\nmore");
    expect(parseSupervisionMessage(raw)).toEqual({
      kind: "supervision",
      count: 2,
      entries: [
        {
          title: "修复 Linux CI 构建",
          todoId: "todo_ci1",
          signal: "review",
          status: "待逐项复核，不代表完成",
          machine: "devbox",
          sessionId: "worker-ci",
          link: "https://hub.example/todos?id=todo_ci1",
          body: "它说：所有 Go 单测与 actionlint 均已通过。",
        },
        {
          title: "排查消息桥接断连",
          todoId: "todo_bridge2",
          signal: "stuck",
          status: "卡住了，请现在处置",
          machine: "devbox",
          sessionId: "worker-bridge",
        },
      ],
    });
  });

  it("wraps conversation relays as clickable conversation cards", () => {
    expect(
      parseSourceCard("构建已完成，详情见 `dist/`", {
        kind: "conversation",
        conversation_id: "conv-build",
        title: "Build review",
      }),
    ).toEqual({
      kind: "conversation",
      conversationId: "conv-build",
      title: "Build review",
      body: "构建已完成，详情见 `dist/`",
    });
  });
});
