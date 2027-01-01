package secrets

// The pattern of a private key block (GitHub #1426; output-guard-wiring
// design, the amendment of that number). Until then it was the BEGIN line
// alone, and the key's body stayed in the text.
//
// The pattern takes the BEGIN line always, and what follows only as far as it
// looks like a key: up to an END line whatever the length of the body lines,
// and without an END line (a text that was cut) only lines of at least 20
// base64 characters. So a BEGIN line in prose or source code takes nothing
// after it.
//
// A line break is a real one or an escaped one (\\n in a JSON string, more
// backslashes when the JSON is nested). No part matches a quote inside an
// escaped text, and an escape sequence is taken whole or not at all, so the
// match stays inside its JSON string (the invariant at Redact).
const (
	// "-----BEGIN " stays a literal prefix: the regexp engine then searches
	// a text without a key about as fast as strings.Index.
	pkLabel = `(?:[A-Z0-9]+ ){0,3}PRIVATE KEY(?: BLOCK)?-----`

	// One base64 character; JSON writers may escape /, + and =.
	pkChar = `(?:[A-Za-z0-9+/=]|\\+/|\\+u00(?:2[bBfF]|3[dD]))`

	// What may stand before the text of a line: indentation, the mark of a
	// diff or a quotation, a line number.
	pkMargin = `(?:[ \t>|+-]|\\+t|[0-9]{1,6}(?:[:|\t]|\\+t))*`

	pkBreak = `[ \t]*(?:\r?\n|\\+r\\+n|\\+[nr]|\\+u000[aAdD])` + pkMargin

	// The header lines of PEM (RFC 1421) and PGP armour (RFC 9580). After a
	// real line break the text is in no JSON string, and a value may hold
	// anything. A value holds no five dashes in a row: with a BEGIN line in it,
	// a text of many such lines would be read again from each of them.
	pkHeaderName = `(?:Proc-Type|DEK-Info|Version|Comment|MessageID|Hash|Charset): `
	pkHeaders    = `(?:[ \t]*\r?\n` + pkMargin + pkHeaderName + `(?:-{0,4}[^\r\n-])*-{0,4}` +
		`|` + pkBreak + pkHeaderName + `(?:-{0,4}(?:[^\r\n"\\-]|\\[^\r\n]))*?-{0,4})*`

	pkLongLine = pkChar + `{20,}`
	pkEnd      = `-----END[A-Z0-9 ]*-*`

	privateKeyBlock = `-----BEGIN ` + pkLabel + `(?:` +
		// To the END line, in lines or without any break.
		pkHeaders + `(?:` + pkBreak + `|` + pkChar + `)*` + pkEnd +
		// To the END line, with the line breaks turned into spaces.
		`| +(?:` + pkLongLine + ` +)*(?:` + pkChar + `+ +)?` + pkEnd +
		// No END line.
		`|` + pkHeaders + `(?:(?:` + pkBreak + `)*| +)` + pkLongLine +
		`(?:(?:(?:` + pkBreak + `)+| +)` + pkLongLine + `)*` +
		`)?`

	// What the rule before GitHub #1426 left in stored text: its marker, and
	// behind it the key, where the entropy rule may have replaced lines (also
	// with the n of an escaped line break, hence the backslashes).
	//
	// Today's rule leaves the same marker, so text that merely follows one must
	// not match: the key must run to a private key's END line, or, cut off, be
	// two lines or more with a full one of 60 characters among them.
	oldEntropy = `\\*\[REDACTED:entropy\]`
	oldSpace   = `(?:(?:` + pkBreak + `)+| +)`
	oldFull    = pkChar + `{60,}`
	oldLine    = `(?:` + oldSpace + pkLongLine + `|` + oldSpace + `?` + oldEntropy + `)`
	// No other marker in a header value: from each marker of a hostile text the
	// rest would be read again.
	oldHeaders = `(?:[ \t]*\r?\n` + pkMargin + pkHeaderName + `(?:[^\r\n\[]|\[[^\r\nR]|` + oldEntropy + `)*` +
		`|` + pkBreak + pkHeaderName + `(?:[^\r\n"\\\[]|\\[^\r\n\[]|\[[^\r\nR"\\]|` + oldEntropy + `)*?)*`

	privateKeyRemainder = `\[REDACTED:private_key_block\]` + oldHeaders + `(?:` +
		`(?:` + pkBreak + `|` + pkChar + `|` + oldEntropy + `)*-----END ` + pkLabel +
		`| +(?:(?:` + pkLongLine + `|` + oldEntropy + `) +)*(?:` + pkChar + `+ +)?-----END ` + pkLabel +
		`|` + oldFull + oldLine + `*` +
		`|(?:` + oldSpace + `?` + oldEntropy + `)+` + oldSpace + oldFull + oldLine + `*` +
		`|` + oldSpace + oldFull + oldLine + `+` +
		`)`
)
