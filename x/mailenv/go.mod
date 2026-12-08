module github.com/sollniss/dokime/x/mailenv

go 1.27.0

require (
	github.com/sollniss/dokime v0.0.0
	github.com/sollniss/dokime/x/htmlq v0.0.0-00010101000000-000000000000
	golang.org/x/net v0.52.0
)

require (
	github.com/PuerkitoBio/goquery v1.12.0 // indirect
	github.com/andybalholm/cascadia v1.3.3 // indirect
	golang.org/x/text v0.35.0 // indirect
)

replace github.com/sollniss/dokime => ../..

replace github.com/sollniss/dokime/x/htmlq => ../htmlq
