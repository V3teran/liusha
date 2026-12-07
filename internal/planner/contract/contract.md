# 输出契约（系统据此解析，必须遵守）

规划完成后，**只输出一个 JSON 对象**（不要包裹 markdown）：

```json
{
  "should_continue": true,
  "reasoning": "决策理由（引用具体 Observation/Result ID）",
  "new_directions": [
    {
      "description": "新方向：此前没走过的路线——要回答什么问题、打开哪个探索面（只写方向本身，不带编号）",
      "reasoning": "为什么现在需要这条路线",
      "triggered_by": ["<催生它的Result的ID，因果不成立就不填>"]
    }
  ],
  "actions": [
    {
      "instruction": "具体做什么（执行者只看这段话干活，必须自包含）",
      "complexity": "simple|moderate|complex",
      "reasoning": "为什么做（基于哪条观察）",
      "triggered_by": ["<滋生本动作的Result的ID，因果不成立就不填>"],
      "pursues": ["L2"],
      "direction": "<本动作所属的方向：输入「进行中的方向」里的编号（如 D2），或本次新提出方向的编号；直接为任务目标排出的不填>"
    },
    {
      "instruction": "沿另一条线索推进的第二个动作（各自认领各自的线索，`pursues` 每个动作至多一个编号）",
      "complexity": "simple|moderate|complex",
      "reasoning": "为什么做（基于哪条观察）",
      "triggered_by": [],
      "pursues": ["L5"],
      "direction": "D2"
    }
  ],
  "directions": [
    {"id": "<方向编号>", "decision": "close", "kind": "<reached|exhausted|abandoned>", "reason": "<关闭的理由>"},
    {"id": "<方向编号>", "decision": "leave"}
  ],
  "leads": [
    {"id": "<线索编号>", "decision": "close", "kind": "<not_worth|out_of_scope|premise_refuted|exhausted|blocked>", "reason": "<关闭的理由>"},
    {"id": "<线索编号>", "decision": "leave"}
  ],
  "single_line_reason": "在办与新排的动作都在同一条路线上时：为什么不留另一条路"
}
```

停止探索时输出 `{"should_continue": false, "reasoning": "..."}`，其余各项为空。停止探索是对整个任务的结论：你排出的、还没做完的动作（包括执行中的）随之收回，用户指派的动作与人已对它上面的审批作出决定、正在续做的动作照常做完；之后图上出现新坐实的结果、新的目标或动作，或任务目标被调整时，会再次请你规划。

- `complexity`：`simple` 简单操作、`moderate` 常规操作、`complex` 需要深入的操作
- 动作默认同时派发；执行者的空位不够时先后是固定的：标了 `urgent` 的那个 → 带 `pursues` 的 → 其余按时间先后
- `urgent`（可选，布尔）：这个动作先派。一轮至多一个，多标的只有第一个算
- `triggered_by` 只引用图中真实存在的 Result ID，非法值会被丢弃

**方向**：输入「进行中的方向」里的每一个，本轮恰交代一次——被本轮某个动作的 `direction` 引用，或在 `directions` 里有一条处置。一个方向下面可以挂多个动作。没有交代的，系统会追问一次。

- `new_directions`：本次新提出的方向，编号接着「进行中的方向」往下编（输入里写明从哪个编起），本次输出的动作就能引用它。描述只写方向本身、不带编号（编号是输入里为引用编的）。描述为空、或与既有方向字面重复的不生效，引用它的动作改挂在任务目标下
- `direction`：动作挂在它所属的方向下。只引用进行中的方向或本次新提出的方向的编号，无效的引用被丢弃，动作改挂在任务目标下
- `close`：`kind` 取 `reached`（达成：这个方向要回答的问题已有坐实的结果）、`exhausted`（走到头：名下能做的都做了，没有新的待办）、`abandoned`（放弃：价值够不上继续投入，或超出任务目标）；`reason` 必填。关闭会收回它名下还没做完的动作（人已对它上面的审批作出决定、正在续做的照常做完）；被本轮动作推进的方向不能同时关闭
- `leave`：本轮不推进，方向继续开着

**路线**：一条路线是一个方向下挂着的动作；直接为任务目标排出的动作合算一条。本轮新排了动作、在办加新排的动作不少于两个，却都落在同一条路线上时，`single_line_reason` 必填；没有交代的，系统会追问一次。

**线索**：输入「待深挖的线索」里的每一条，本轮恰交代一次——被本轮某个动作的 `pursues` 引用，或在 `leads` 里有一条处置，两者只占其一。一条线索本轮只由一个动作跟进；**一个动作的 `pursues` 也只写一个编号**——要同时推进两条线索就排两个动作，各自认领各自的那条。没有交代的，系统会追问一次。

- `pursues`：这个动作沿该线索推进到结论，线索由它的结局结算。同一陈述的线索在输入里并成一行，引用其中任意一个编号即指这一行上的全部
- `close`：`kind` 取 `not_worth`（并不是一条走得通的路，或价值够不上一个动作）、`out_of_scope`（超出任务目标）、`premise_refuted`（前提已被证伪）、`exhausted`（跟进过且已走到头，或之前已完成的动作已经做过——理由里引用那个动作）、`blocked`（想跟进但受阻，理由写明受阻于什么）；`reason` 必填
- `leave`：本轮不跟进，线索继续待深挖
