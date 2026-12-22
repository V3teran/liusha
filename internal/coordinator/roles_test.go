package coordinator

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 四个角色各管一件事，彼此只经探索图与共享的底座（agentbase、closingreview、explorationgraph…）
// 往来，不引用对方的包：规划者不认评估者的词表，评估者不借执行者的函数。装配只在本包做——
// 一个角色要改另一个角色的行为时，得先想清楚这件事该不该由它管。
//
// 词表与共用的机制放在共享包里（出圈原因的词表在 explorationgraph，批准的那次调用怎么补上在
// agentbase）。测试代码同样不引用别的角色：测试里造数据用共享包的类型。
func TestRolePackagesDoNotImportEachOther(t *testing.T) {
	const modulePrefix = "github.com/V3teran/liusha/internal/"
	roles := []string{"planner", "executor", "evaluator", "monitor"}
	for _, role := range roles {
		others := map[string]bool{}
		for _, other := range roles {
			if other != role {
				others[other] = true
			}
		}
		root := filepath.Join("..", role)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				val, err := strconv.Unquote(imp.Path.Value)
				if err != nil || !strings.HasPrefix(val, modulePrefix) {
					continue
				}
				target := strings.TrimPrefix(val, modulePrefix)
				// 只看角色包本身；它的子包（如 planner/contract）是这个角色自己的契约。
				if others[target] {
					t.Errorf("%s 引用了另一个角色：%s", path, val)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("扫描 %s: %v", root, err)
		}
	}
}
