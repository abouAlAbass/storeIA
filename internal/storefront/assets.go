package storefront

import _ "embed"

//go:embed assets/cod-checkout.js
var codCheckoutJS []byte

//go:embed assets/storefront.css
var storefrontCSS []byte

// CODCheckoutJS returns the embedded minimal Alpine.js COD checkout component (< 10 KiB).
func CODCheckoutJS() []byte {
	return codCheckoutJS
}

// StorefrontCSS returns the embedded minified Tailwind CSS v4 storefront stylesheet.
func StorefrontCSS() []byte {
	return storefrontCSS
}
