package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/sandbox/browser"
)

// maxReleaseBody 是释放请求体的上限：只有批次、run ID 与序号。
const maxReleaseBody = 4096

// handleRelease 处理 POST /tasks/{id}/release：关闭任务的浏览器会话，结束任务的全部进程，断开
// 任务的隧道。
// 只动该任务，并发任务不受影响；任务没有遗留资源时是空操作。
//
// 释放以 run 的名义发出（sandbox.ReleaseRequest，字段全部必填）：run 比任务的栅栏旧（任务已被
// 更新的 run 接手，见 fence.go）时不结束任何东西，响应的 handed_over_to 写明接手的 run。
func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	if !isPathSafe(taskID) {
		writeError(w, http.StatusBadRequest, "task id must be [A-Za-z0-9._-]{1,64}")
		return
	}
	var req sandbox.ReleaseRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxReleaseBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "decode request: %v", err)
		return
	}
	if !isPathSafe(req.AssignmentID) || !isPathSafe(req.AgentRunID) {
		writeError(w, http.StatusBadRequest, "assignment_id / agent_run_id must be [A-Za-z0-9._-]{1,64}")
		return
	}
	if req.RunSeq <= 0 {
		writeError(w, http.StatusBadRequest, "run_seq must be > 0")
		return
	}
	dirs, err := s.ensureTaskDirs(req.AssignmentID, taskID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "%v", err)
		return
	}

	unlock := s.taskLocks.lock(taskID)
	defer unlock()
	err = admitRun(dirs.state, req.AgentRunID, req.RunSeq)
	var handedOver *errHandedOver
	if errors.As(err, &handedOver) {
		releaseLog.Info().Str("task_id", taskID).Str("agent_run_id", req.AgentRunID).Int64("run_seq", req.RunSeq).
			Str("handed_over_to", handedOver.to.AgentRunID).Msg("任务已由更新的 run 接手，释放请求不结束任何东西")
		writeJSON(w, http.StatusOK, sandbox.ReleaseResult{HandedOverTo: handedOver.to.AgentRunID})
		return
	}
	if err != nil {
		// 栅栏没推进上去不妨碍释放：本 run 不比栅栏旧，任务的资源归它收尾。
		releaseLog.Warn().Err(err).Str("task_id", taskID).Msg("推进 run 栅栏失败，照常释放")
	}
	res := s.releaseTask(r.Context(), taskID)
	releaseLog.Info().Str("task_id", taskID).Str("agent_run_id", req.AgentRunID).Int64("run_seq", req.RunSeq).
		Int("browsers", res.Browsers).Int("processes", res.Processes).Int("tunnels", res.Tunnels).Msg("任务资源已释放")
	writeJSON(w, http.StatusOK, res)
}

// releaseTask 结束任务的全部浏览器会话、进程与隧道：先接手任务的浏览器服务，再优雅关浏览器
// （服务关闭 chromium 后退出），再兜底结束任务的其余进程，最后收尾服务与端点、断开隧道。
func (s *Server) releaseTask(ctx context.Context, taskID string) sandbox.ReleaseResult {
	stopping := s.browsers.stopTask(taskID)
	browsers, err := browser.ReleaseTask(ctx, s.cfg.BrowserDir, taskID)
	if err != nil {
		releaseLog.Warn().Err(err).Str("task_id", taskID).Msg("部分浏览器会话关闭失败")
	}
	res := sandbox.ReleaseResult{Browsers: browsers, Processes: s.procs.killTask(taskID)}
	s.browsers.finishTask(s, taskID, stopping)
	res.Tunnels = s.tunnels.closeTask(taskID)
	return res
}
