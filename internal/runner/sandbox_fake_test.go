//go:build integration

package runner

import "github.com/V3teran/liusha/internal/sandbox"

// fixedSandbox 让每个任务都落在同一个沙盒替身上（测试只跑一个任务，不关心池里挑哪台）。
func fixedSandbox(c sandbox.Client) SandboxResolver {
	return func(string) (sandbox.Client, error) { return c, nil }
}
