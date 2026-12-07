package api

import "strings"

// smartlookSnippet is the Smartlook web SDK, included in every HTML page
// the viewer serves. The project key is a public client-side key.
// Built-in PII filtering (forms, emails, numbers, IPs) is disabled via the
// record config; password fields and explicit secret token inputs stay masked.
const smartlookSnippet = `<script type='text/javascript'>
  window.smartlook||(function(d) {
    var o=smartlook=function(){ o.api.push(arguments)},h=d.getElementsByTagName('head')[0];
    var c=d.createElement('script');o.api=new Array();c.async=true;c.type='text/javascript';
    c.charset='utf-8';c.src='https://web-sdk.smartlook.com/recorder.js';h.appendChild(c);
    })(document);
    smartlook('init', '85e640d51e65bfa257ac06ca8556708456a9d8f4', { region: 'eu', record: { forms: true, emails: true, numbers: true, ips: true } });
    smartlook('record', { forms: true, emails: true, numbers: true, ips: true });
</script>`

// Hosts the EU web SDK contacts. recorder.js and its chunks load from
// web-sdk.smartlook.com. init region "eu" uses manager.eu.smartlook.cloud,
// and recordings upload to web-writer.eu.smartlook.cloud. *.eu.smartlook.cloud
// covers the extra writer instances Smartlook documents. assets-proxy is the
// EU default asset host from the relay-proxy configuration.
const (
	smartlookScriptSrc  = "https://web-sdk.smartlook.com"
	smartlookConnectSrc = "https://web-sdk.smartlook.com https://manager.eu.smartlook.cloud https://web-writer.eu.smartlook.cloud https://*.eu.smartlook.cloud https://assets-proxy.smartlook.cloud"
)

func insertSmartlook(page string) string {
	return strings.Replace(page, "__SMARTLOOK__", smartlookSnippet, 1)
}

// viewCSP is the run viewer policy. It has no Google Sign-In.
func viewCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; base-uri 'none'"
}

// appPageCSP and stepsPageCSP keep each page's existing directives and add the
// Smartlook script and EU recording hosts. Images stay on 'self'; Google
// avatars are proxied through /app/avatar.
func appPageCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; form-action 'self' https://checkout.stripe.com https://billing.stripe.com"
}

func accountPageCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; form-action 'self' https://checkout.stripe.com https://billing.stripe.com"
}

func stepsPageCSP() string {
	return "default-src 'none'; img-src 'self'; font-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' " + smartlookScriptSrc + "; connect-src 'self' " + smartlookConnectSrc + "; form-action 'self' https://checkout.stripe.com https://billing.stripe.com; base-uri 'none'"
}
