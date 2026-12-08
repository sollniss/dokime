module github.com/sollniss/dokime/x

go 1.27.0

replace (
	github.com/sollniss/dokime => ../
	github.com/sollniss/dokime/x/fake => ./fake
	github.com/sollniss/dokime/x/htmlq => ./htmlq
	github.com/sollniss/dokime/x/jsonq => ./jsonq
)

require (
	github.com/PuerkitoBio/goquery v1.12.0
	github.com/sollniss/dokime v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/fake v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/htmlq v0.0.0-00010101000000-000000000000
	github.com/sollniss/dokime/x/jsonq v0.0.0-00010101000000-000000000000
)

require (
	github.com/andybalholm/cascadia v1.3.3 // indirect
	github.com/brianvoe/gofakeit/v7 v7.15.0 // indirect
	github.com/tidwall/gjson v1.19.0 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.0 // indirect
	golang.org/x/net v0.52.0 // indirect
)
