package htmlq

import (
	"fmt"
	"strconv"

	"github.com/PuerkitoBio/goquery"

	"github.com/sollniss/dokime/assertion"
	"github.com/sollniss/dokime/ext"
)

// HTMLExt is the response mixin that adds [HTMLExt.HTML] queries with CSS
// selectors. The assertions return the composite response type.
type HTMLExt[Self any] struct {
	*ext.MixinBase[Self]
}

// Document decodes the response body as HTML and returns a
// [*goquery.Document]. If Document cannot decode the body, it fails the test
// and stops it.
//
// Do not change the elements of the document. All assertions and check
// functions on the same response read the same [*goquery.Document].
func (e *HTMLExt[Self]) Document() *goquery.Document {
	e.Payload.T.Helper()
	doc, err := document(e.Payload)
	if err != nil {
		e.Chain.Derive("Document").Failf("decode", "%s", err.Error())
		e.Payload.T.FailNow()
	}
	return doc
}

// HTML finds the elements that match the CSS selector and returns an
// [HTMLAsserter] for them. If the CSS selector is invalid or the body is not
// HTML, every assertion on the [HTMLAsserter] fails.
func (e *HTMLExt[Self]) HTML(selector string) *HTMLAsserter[Self] {
	a := &HTMLAsserter[Self]{
		base:  e.MixinBase,
		chain: e.Chain.DeriveCall("HTML", selector),
	}
	a.sel, a.err = find(e.Payload, selector)
	a.bindSet()
	return a
}

// HTMLAsserter runs assertions on the elements that a CSS selector matches.
// Every assertion method returns Self, so the response chain continues. After
// an assertion on the response fails, later assertions on the same response do
// nothing.
//
// The assertions of the embedded [assertion.Set] apply to all elements, for
// example Count, AtLeast, and None. [HTMLAsserter.Exists] also does. All other assertions apply to the first element. If no
// element matches the CSS selector, these assertions fail.
type HTMLAsserter[Self any] struct {
	assertion.Set[Self, *HTMLAsserter[Self]]

	base  *ext.MixinBase[Self]
	chain *assertion.Chain
	sel   *goquery.Selection
	err   error // the CSS selector is invalid, or the body is not HTML
	// at is true for an HTMLAsserter from At. The failure message for no
	// element then names the index and the length of the parent.
	at        bool
	index     int
	parentLen int
}

// bindSet gives the embedded set the elements of a.
func (a *HTMLAsserter[Self]) bindSet() {
	n := 0
	if a.sel != nil {
		n = a.sel.Length()
	}
	a.Set = assertion.NewSet(assertion.SetConfig[Self, *HTMLAsserter[Self]]{
		Owner: a.base.Owner,
		Chain: a.chain,
		Len:   n,
		At:    a.At,
		Empty: func() *HTMLAsserter[Self] { return a.At(n) },
		Noun:  "element",
		Err:   a.err,
	})
}

// noneMessage returns the failure message for an assertion on no element.
func (a *HTMLAsserter[Self]) noneMessage() string {
	if !a.at {
		return noElement
	}
	return fmt.Sprintf("no element at index %d: the selector matches %d element(s)", a.index, a.parentLen)
}

// usable reports whether the assertion continues.
func (a *HTMLAsserter[Self]) usable(op string) bool {
	a.base.Payload.T.Helper()
	if a.chain.Failed() {
		return false
	}
	if a.err != nil {
		a.chain.Derive(op).Failf("decode", "%s", a.err.Error())
		return false
	}
	return true
}

func (a *HTMLAsserter[Self]) assertAll(
	op string,
	compare func(*goquery.Selection) string,
) Self {
	a.base.Payload.T.Helper()
	if a.usable(op) {
		if msg := compare(a.sel); msg != "" {
			a.chain.Derive(op).Failf("assert", "%s", msg)
		}
	}
	return a.base.Owner
}

// assert is the form of assertAll for the first element.
func (a *HTMLAsserter[Self]) assert(
	op string,
	compare func(*goquery.Selection) string,
) Self {
	a.base.Payload.T.Helper()
	return a.assertAll(op, func(sel *goquery.Selection) string {
		if sel.Length() == 0 {
			return a.noneMessage()
		}
		return compare(sel.First())
	})
}

// At returns an [HTMLAsserter] for the element at index i of the elements
// that match the CSS selector. The first element has the index 0. An index
// below 0 counts from the last element, so -1 is the last element. If there is
// no element at the index, the assertions on the result fail.
func (a *HTMLAsserter[Self]) At(i int) *HTMLAsserter[Self] {
	at := &HTMLAsserter[Self]{
		base:  a.base,
		chain: a.chain.DeriveCall("At", strconv.Itoa(i)),
		err:   a.err,
	}
	if a.sel != nil {
		at.sel = a.sel.Eq(i)
		at.at, at.index, at.parentLen = true, i, a.sel.Length()
	}
	at.bindSet()
	return at
}

// Get returns the [*goquery.Selection] of the elements and ends the chain. Do
// not change the elements, because all assertions on the response read them.
// If the CSS selector is invalid, Get fails the test and stops it. If an
// assertion on the response failed before, Get also stops the test.
func (a *HTMLAsserter[Self]) Get() *goquery.Selection {
	a.base.Payload.T.Helper()
	if !a.usable("Get") {
		a.base.Payload.T.FailNow()
	}
	return a.sel
}

// Exists checks that 1 or more elements match the CSS selector.
func (a *HTMLAsserter[Self]) Exists() Self {
	a.base.Payload.T.Helper()
	return a.assert("Exists", func(*goquery.Selection) string { return "" })
}

// Text checks that the text of the first element is equal to the given text.
// The text of an element includes the text of the elements inside it. The
// whitespace of the HTML source has no effect.
func (a *HTMLAsserter[Self]) Text(want string) Self {
	a.base.Payload.T.Helper()
	return a.assert("Text", func(el *goquery.Selection) string {
		return compareText(el, want)
	})
}

// TextContains checks that the text of the first element contains the given
// part. It prepares the text and the part in the same way as
// [HTMLAsserter.Text].
func (a *HTMLAsserter[Self]) TextContains(part string) Self {
	a.base.Payload.T.Helper()
	return a.assert("TextContains", func(el *goquery.Selection) string {
		return compareTextContains(el, part)
	})
}

// Attr checks that the first element has the attribute with the given name. The
// value of the attribute must be equal to the given value. An attribute without
// a value, for example "disabled", has the empty string as its value.
func (a *HTMLAsserter[Self]) Attr(name, want string) Self {
	a.base.Payload.T.Helper()
	return a.assert("Attr", func(el *goquery.Selection) string {
		return compareAttr(el, name, want)
	})
}

// Class checks that the first element has each of the given classes. The
// element can have more classes.
func (a *HTMLAsserter[Self]) Class(classes ...string) Self {
	a.base.Payload.T.Helper()
	return a.assert("Class", func(el *goquery.Selection) string {
		return compareClass(el, classes)
	})
}

// InnerHTML checks that the HTML inside the first element is equal to the given
// HTML. Different ways to write the same HTML are equal. The whitespace at the
// start and the end has no effect, but the whitespace between the elements
// must be the same.
func (a *HTMLAsserter[Self]) InnerHTML(want string) Self {
	a.base.Payload.T.Helper()
	return a.assert("InnerHTML", func(el *goquery.Selection) string {
		return compareInnerHTML(el, want)
	})
}
