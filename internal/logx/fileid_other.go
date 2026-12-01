//go:build !unix && !windows

package logx

import "os"

// fileIdentity 在没有文件身份可取的平台上返回空串：续读退回只按长度判断轮转。
func fileIdentity(*os.File, os.FileInfo) string { return "" }
