package httpapi

import (
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
)

// 页号极大时偏移量 (page-1)*size 不得溢出成负数：内存分页会以负下标切片 panic（500），
// 交给库的负偏移也会报错。越过末页就是空页。
func TestPagination_HugePageIsEmptyNotOverflow(t *testing.T) {
	huge := strconv.Itoa(1 << 62)
	page, size := parsePagination(huge, "100", 20, 100)
	if off := (page - 1) * size; off < 0 {
		t.Fatalf("偏移量溢出为负: page=%d size=%d off=%d", page, size, off)
	}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/?page="+huge+"&size=100", nil)
	got, total := pageOf(c, []int{1, 2, 3}, 20, 100)
	if len(got) != 0 || total != 3 {
		t.Fatalf("越过末页应为空页，得 %v total=%d", got, total)
	}
}
