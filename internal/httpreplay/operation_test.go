package httpreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOperationFields(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		url     string
		headers map[string]string
		body    string
		want    map[string]string
	}{
		{name: "缺省 GET，空的参数不出现", url: "http://127.0.0.1/",
			want: map[string]string{"method": "GET", "url": "http://127.0.0.1/"}},
		{name: "方法大写、去空白", method: " delete ", url: " http://127.0.0.1/x ",
			want: map[string]string{"method": "DELETE", "url": "http://127.0.0.1/x"}},
		{name: "网址与正文解开编码", method: "POST", url: "http://127.0.0.1/?q=%2520a", body: "a%3D1%26b%3D%2527",
			want: map[string]string{"method": "POST", "url": "http://127.0.0.1/?q= a", "body": "a=1&b='"}},
		{name: "至多解三遍", url: "http://127.0.0.1/?q=%25252520",
			want: map[string]string{"method": "GET", "url": "http://127.0.0.1/?q=%20"}},
		{name: "解不开的保留原样", url: "http://127.0.0.1/?q=%zz",
			want: map[string]string{"method": "GET", "url": "http://127.0.0.1/?q=%zz"}},
		{name: "请求头小写排序、去会话头与空名", url: "http://127.0.0.1/",
			headers: map[string]string{"X-B": " 2 ", "Accept": "*/*", "Cookie": "sid=1", "AUTHORIZATION": "Bearer t", " ": "x"},
			want:    map[string]string{"method": "GET", "url": "http://127.0.0.1/", "headers": "accept: */*\nx-b: 2"}},
		{name: "只有会话头：不出现请求头", url: "http://127.0.0.1/", headers: map[string]string{"Cookie": "sid=1"},
			want: map[string]string{"method": "GET", "url": "http://127.0.0.1/"}},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, OperationFields(tc.method, tc.url, tc.headers, tc.body), tc.name)
	}
}
