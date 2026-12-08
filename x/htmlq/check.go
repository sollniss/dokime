// This file contains the check functions. They provide the HTML assertions as
// [assertion.PayloadCheck] values for the Check method of each protocol, for
// example the Check method of an HTTP response.

package htmlq

import (
	"fmt"

	"github.com/PuerkitoBio/goquery"

	"github.com/sollniss/dokime/assertion"
)

// check creates the [assertion.PayloadCheck] of an assertion on the first element
// that matches the CSS selector.
func check(
	selector, op string,
	compare func(*goquery.Selection) string,
) assertion.PayloadCheck {
	return checkAll(selector, op, func(sel *goquery.Selection) string {
		if sel.Length() == 0 {
			return noElement
		}
		return compare(sel.First())
	})
}

// checkAll creates the [assertion.PayloadCheck] of an assertion on all elements
// that the CSS selector matches.
func checkAll(
	selector, op string,
	compare func(*goquery.Selection) string,
) assertion.PayloadCheck {
	return func(p *assertion.Payload) error {
		sel, err := find(p, selector)
		if err != nil {
			return failure(selector, op, err.Error())
		}
		if msg := compare(sel); msg != "" {
			return failure(selector, op, msg)
		}
		return nil
	}
}

// failure creates the error of a check function. The message has the same
// start as the failure messages of the mixin.
func failure(selector, op, msg string) error {
	return fmt.Errorf("HTML(%s).%s: %s", selector, op, msg)
}

// Exists returns a check that 1 or more elements match the CSS selector.
func Exists(selector string) assertion.PayloadCheck {
	return check(selector, "Exists", func(*goquery.Selection) string { return "" })
}

// None returns a check that no element matches the CSS selector.
func None(selector string) assertion.PayloadCheck {
	return checkAll(selector, "None", func(sel *goquery.Selection) string {
		return compareCount(sel, 0)
	})
}

// Count returns a check that exactly n elements match the CSS selector.
func Count(selector string, n int) assertion.PayloadCheck {
	return checkAll(selector, "Count", func(sel *goquery.Selection) string {
		return compareCount(sel, n)
	})
}

// Text returns a check that the text of the first element is equal to the given
// text. See [HTMLAsserter.Text] for the rules of the comparison.
func Text(selector, want string) assertion.PayloadCheck {
	return check(selector, "Text", func(el *goquery.Selection) string {
		return compareText(el, want)
	})
}

// TextContains returns a check that the text of the first element contains
// the given part.
func TextContains(selector, part string) assertion.PayloadCheck {
	return check(selector, "TextContains", func(el *goquery.Selection) string {
		return compareTextContains(el, part)
	})
}

// Attr returns a check that the first element has the attribute with the given
// name. The value of the attribute must be equal to the given value.
func Attr(selector, name, want string) assertion.PayloadCheck {
	return check(selector, "Attr", func(el *goquery.Selection) string {
		return compareAttr(el, name, want)
	})
}

// Class returns a check that the first element has each of the given classes.
// The element can have more classes.
func Class(selector string, classes ...string) assertion.PayloadCheck {
	return check(selector, "Class", func(el *goquery.Selection) string {
		return compareClass(el, classes)
	})
}

// InnerHTML returns a check that the HTML inside the first element is equal to
// the given HTML. See [HTMLAsserter.InnerHTML] for the rules of the comparison.
func InnerHTML(selector, want string) assertion.PayloadCheck {
	return check(selector, "InnerHTML", func(el *goquery.Selection) string {
		return compareInnerHTML(el, want)
	})
}
