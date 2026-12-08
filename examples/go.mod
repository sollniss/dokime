module github.com/sollniss/dokime/examples

go 1.27.0

replace (
	github.com/sollniss/dokime => ../
	github.com/sollniss/dokime/x => ../x
	github.com/sollniss/dokime/x/fake => ../x/fake
	github.com/sollniss/dokime/x/grpcenv => ../x/grpcenv
)

require (
	github.com/PuerkitoBio/goquery v1.12.0
	github.com/coder/websocket v1.8.15
	github.com/gkampitakis/go-snaps v0.5.25
	github.com/sollniss/dokime v0.0.0
	github.com/sollniss/dokime/x v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/fake v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/grpcenv v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/htmlq v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/httpexpect v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/jsonq v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/mailenv v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/websocket v0.0.0-00010101000000-000000000000
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/grpc v1.83.1
	google.golang.org/protobuf v1.36.12
	modernc.org/sqlite v1.50.0
)

require (
	github.com/TylerBrock/colorjson v0.0.0-20200706003622-8a50f05110d2 // indirect
	github.com/ajg/form v1.5.1 // indirect
	github.com/andybalholm/brotli v1.0.4 // indirect
	github.com/andybalholm/cascadia v1.3.3 // indirect
	github.com/brianvoe/gofakeit/v7 v7.15.0 // indirect
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/fatih/color v1.15.0 // indirect
	github.com/fatih/structs v1.1.0 // indirect
	github.com/gavv/httpexpect/v2 v2.17.0 // indirect
	github.com/gkampitakis/ciinfo v0.3.4 // indirect
	github.com/gobwas/glob v0.2.3 // indirect
	github.com/goccy/go-yaml v1.19.2 // indirect
	github.com/google/go-querystring v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/gorilla/websocket v1.4.2 // indirect
	github.com/imkira/go-interpol v1.1.0 // indirect
	github.com/klauspost/compress v1.15.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/maruel/natural v1.3.0 // indirect
	github.com/mattn/go-colorable v0.1.13 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/mitchellh/go-wordwrap v1.0.1 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/pmezard/go-difflib v1.0.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/rogpeppe/go-internal v1.13.1 // indirect
	github.com/sanity-io/litter v1.5.5 // indirect
	github.com/sergi/go-diff v1.4.0 // indirect
	github.com/stretchr/testify v1.6.0 // indirect
	github.com/tidwall/gjson v1.19.0 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	github.com/valyala/fasthttp v1.40.0 // indirect
	github.com/xeipuuv/gojsonpointer v0.0.0-20190905194746-02993c407bfb // indirect
	github.com/xeipuuv/gojsonreference v0.0.0-20180127040603-bd5ef7bd5415 // indirect
	github.com/xeipuuv/gojsonschema v1.2.0 // indirect
	github.com/yalp/jsonpath v0.0.0-20180802001716-5cc68e5049a0 // indirect
	github.com/yudai/gojsondiff v1.0.0 // indirect
	github.com/yudai/golcs v0.0.0-20170316035057-ecda9a501e82 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sys v0.45.0 // indirect
	golang.org/x/text v0.37.0 // indirect
	gopkg.in/yaml.v3 v3.0.0 // indirect
	modernc.org/libc v1.72.0 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.11.0 // indirect
	moul.io/http2curl/v2 v2.3.0 // indirect
)

replace (
	github.com/sollniss/dokime/x/htmlq => ../x/htmlq
	github.com/sollniss/dokime/x/httpexpect => ../x/httpexpect
	github.com/sollniss/dokime/x/jsonq => ../x/jsonq
)

replace github.com/sollniss/dokime/x/websocket => ../x/websocket

replace github.com/sollniss/dokime/x/mailenv => ../x/mailenv
