package workgroup

// kindNames 是工作项类别的说法，与探索图上的词一致。只此一份：消息正文后附的引用清单与回应轮的
// 输入都经 Ref.KindName 取——各存一份时，类别增加只有改到的那一处跟着变，另一处静默回退成代码。
var kindNames = map[string]string{"objective": "目标", "action": "动作", "observation": "观察", "hypothesis": "假设", "result": "结果"}

// KindName 是这件工作项类别的说法；没有登记的类别照原代码写。
func (r Ref) KindName() string {
	if name, ok := kindNames[r.Kind]; ok {
		return name
	}
	return r.Kind
}
