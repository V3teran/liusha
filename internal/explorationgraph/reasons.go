package explorationgraph

// 假设出圈的原因词表。两者都写在假设节点的元数据上（refute_reason / inconclusive_reason），
// 规划者据原因决定是换配方重试还是方向作废，监察者据它判断方向作废没有——词表属于图，
// 判定哪一个的是评估者（见 evaluator 的 PromotionGate），它不另立一套。
//
// 证伪的原因区分「证据没拿到」与「拿到了证据但主张不成立」：
// 前三种既可由机器（护栏、质量门）判出，也可由评估者在判定里给出；最后一种只属于复现通道，
// 评估者不能给出。
const (
	RefuteNotReproducible         = "not_reproducible"          // 证据没拿到：断言一条都没命中、复放失败或评估者取证不足——主张未被否定，可换配方重试
	RefuteClaimInvalid            = "claim_invalid"             // 主张不成立：证据到手但不支持主张——方向作废
	RefuteAssertNotDiscriminative = "assert_not_discriminative" // 断言无鉴别力：命中的特征在正常情况下也出现，配方构不成证据——须换断言重提
	RefuteInvalidRecipe           = "invalid_recipe"            // 确定性配方缺陷：重放必然同样失败，快速终局出圈
)

// 无定论的原因：主张没有被检验，既不是真也不是假。
const (
	// InconclusiveJudgeUnavailable：评估环节没跑通（评估者不可用，耗尽重试）——判定这一环没跑通，
	// 方向可重试。
	InconclusiveJudgeUnavailable = "judge_unavailable"
	// InconclusiveNotApproved：验证要做的一步被人驳回——主张没有被检验，不是被证伪。规划者不得
	// 原方向重提。
	InconclusiveNotApproved = "not_approved"
)
