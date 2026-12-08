package httpenv_test

import (
	"net/url"
	"testing"

	"github.com/sollniss/dokime/httpenv"
)

type (
	singleParams map[string]string
	multiParams  map[string][]string
)

func TestValues_InfersEachMapType(t *testing.T) {
	single := map[string]string{"q": "shoes"}
	multi := url.Values{"tag": {"red", "sale"}}
	values := func() url.Values { return url.Values{"page": {"2"}} }

	for _, tc := range []struct {
		name string
		req  httpenv.Request
		want string
	}{
		{"map[string]string literal", httpenv.NewRequest().GET("/s").QueryParams(map[string]string{"q": "shoes"}), "/s?q=shoes"},
		{"url.Values literal", httpenv.NewRequest().GET("/s").QueryParams(url.Values{"tag": {"red", "sale"}}), "/s?tag=red&tag=sale"},
		{"map[string][]string literal", httpenv.NewRequest().GET("/s").QueryParams(map[string][]string{"tag": {"red"}}), "/s?tag=red"},
		{"variable", httpenv.NewRequest().GET("/s").QueryParams(single).QueryParams(multi), "/s?q=shoes&tag=red&tag=sale"},
		{"function result", httpenv.NewRequest().GET("/s").QueryParams(values()), "/s?page=2"},
		{"named single map", httpenv.NewRequest().GET("/s").QueryParams(singleParams{"q": "hats"}), "/s?q=hats"},
		{"named multi map", httpenv.NewRequest().GET("/s").QueryParams(multiParams{"tag": {"a", "b"}}), "/s?tag=a&tag=b"},
		{"nil url.Values", httpenv.NewRequest().GET("/s").QueryParams(url.Values(nil)), "/s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.req.Path(); err != nil || got != tc.want {
				t.Errorf("Path() = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestRequest_QueryParamsReplacesNamedKeysOnly(t *testing.T) {
	req := httpenv.NewRequest().GET("/s?keep=1").
		Query("tag", "old").
		Query("page", "1").
		QueryParams(url.Values{"tag": {"red", "sale"}, "page": {}})
	if got, _ := req.Path(); got != "/s?keep=1&tag=red&tag=sale" {
		t.Errorf("Path() = %q, want the new tag values, no page, and keep", got)
	}
}

func TestRequest_FormDataTakesEachMapType(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  httpenv.Request
		want string
	}{
		{"map[string]string", httpenv.NewRequest().POST("/f").FormData(map[string]string{"user": "alice", "plan": "pro"}), "plan=pro&user=alice"},
		{"url.Values", httpenv.NewRequest().POST("/f").FormData(url.Values{"tag": {"new", "vip"}}), "tag=new&tag=vip"},
		{"named single map", httpenv.NewRequest().POST("/f").FormData(singleParams{"user": "bob"}), "user=bob"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(tc.req.BodyBytes()); got != tc.want {
				t.Errorf("body = %q, want %q", got, tc.want)
			}
		})
	}
}
