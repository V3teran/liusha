package main

import (
	"context"
	"errors"
	"sync"
)

// solveRound 以并发窗口做一批题的第 attempt 次尝试。遇致命错误调用 stop（取消全局）。返回
// 这一批的结果，以及是否出现过致命错误。
//
// 取消归调用方：正常返回时不取消，通关任务的收敛观察还要跑完自己的窗口。
func solveRound(ctx context.Context, s *solver, concurrency, attempt int, batch []challenge, stop func()) ([]challengeResult, bool) {
	s.applyDefaults() // 并发开始之前补齐预算缺省，此后只读
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var fatal bool
	results := make([]challengeResult, 0, len(batch))

	for _, ch := range batch {
		select {
		case <-ctx.Done():
			// 全局已取消（致命错误、时限到或信号），不再派发新题。
			wg.Wait()
			return results, fatal
		case sem <- struct{}{}:
		}
		// 致命错误的题先 stop 再释放名额：两路同时就绪时 select 随机选，可能抢到名额，
		// 这里复查一次，全局已取消就不再派发。
		if ctx.Err() != nil {
			<-sem
			wg.Wait()
			return results, fatal
		}
		wg.Add(1)
		go func(ch challenge) {
			defer wg.Done()
			defer func() { <-sem }()
			res, err := s.solve(ctx, ch, attempt)
			mu.Lock()
			results = append(results, res)
			fatal = fatal || (err != nil && isFatal(err))
			mu.Unlock()
			switch {
			case err == nil:
			case isFatal(err):
				s.logger.Error().Err(err).Str("challenge", ch.UniqueCode).
					Msg("致命：跑分任务结束 / token 失效 / 平台拒绝，停止全局")
				stop()
			case ctx.Err() != nil:
				s.logger.Info().Err(err).Str("challenge", ch.UniqueCode).Msg("全局停止，本题中止")
			case !errors.Is(err, errChallengeGone): // 题目不在用例集里已在 solve 里记过
				s.logger.Warn().Err(err).Str("challenge", ch.UniqueCode).Msg("本题这次尝试没走完")
			}
		}(ch)
	}
	wg.Wait()
	return results, fatal
}

// runRounds 先做一遍全部没做过的题，再对「引擎自己放弃」的题各换一个新靶场重试一次
// （平台最佳实践：靶场可能被做坏，先关再开）。重试排在所有没做过的题之后，总时限内做不完
// 就不做。
func runRounds(ctx context.Context, s *solver, concurrency int, pending []challenge, stop func()) []challengeResult {
	results, fatal := solveRound(ctx, s, concurrency, 1, pending, stop)
	if fatal || ctx.Err() != nil {
		return results
	}
	var again []challenge
	for _, r := range results {
		if !r.retryable() {
			continue
		}
		for _, ch := range pending {
			if ch.UniqueCode == r.UniqueCode {
				again = append(again, ch)
				break
			}
		}
	}
	if len(again) == 0 {
		return results
	}
	s.logger.Info().Int("challenges", len(again)).Msg("引擎自己放弃的题换新靶场重试一次")
	second, _ := solveRound(ctx, s, concurrency, 2, again, stop)
	return mergeAttempts(results, second)
}

// mergeAttempts 合并两轮的结果：同一道题以最后一次尝试为准。
func mergeAttempts(first, second []challengeResult) []challengeResult {
	at := make(map[string]int, len(first))
	for i, r := range first {
		at[r.UniqueCode] = i
	}
	for _, r := range second {
		if i, ok := at[r.UniqueCode]; ok {
			first[i] = r
			continue
		}
		at[r.UniqueCode] = len(first)
		first = append(first, r)
	}
	return first
}
