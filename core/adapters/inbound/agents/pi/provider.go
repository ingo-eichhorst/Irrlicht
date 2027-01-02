// provider.go: which provider the session's current model is on, as Pi's own
// transcript says it (issue #2396).
package pi

import (
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// planProviders are Pi's names for the providers whose plan quota Irrlicht reads
// with the login that Pi stores (login.go), from the Pi 1.12.0 package:
// dist/providers/zai.js and kimi-coding.js of @earendil-works/pi-ai. Its
// zai-coding-cn is another product on another host and is not one of them.
var planProviders = map[string]string{
	"zai":         session.ProviderZai,
	"kimi-coding": session.ProviderKimi,
}

// TranscriptProvider implements agent.ProviderEvidencer. Of a model change and
// an answer the later one counts. An answer names the provider that gave it, so
// with a virtual model of a Pi extension, which can send each turn to another
// provider, this follows the answers.
func (p *Parser) TranscriptProvider() string { return p.provider }

// noteModelChange reads the provider of a model_change line. One that names no
// provider is session.ProviderOther: the model before it is gone, so its
// provider is not the current one any more.
func (p *Parser) noteModelChange(raw map[string]interface{}) {
	p.provider = providerOf(raw)
}

// noteAnswer reads the provider of an assistant message. One without the field
// says nothing new.
func (p *Parser) noteAnswer(message map[string]interface{}) {
	if state, _ := classifyPiProviderRoute(message); state != piProviderRouteAbsent {
		p.provider = providerOf(message)
	}
}

// providerOf is line's "provider" as a session.Provider* constant, or
// session.ProviderOther for a name without one and for a field it cannot read.
func providerOf(line map[string]interface{}) string {
	if _, provider := classifyPiProviderRoute(line); provider != "" {
		return provider
	}
	name, _ := line["provider"].(string)
	if provider, ok := planProviders[name]; ok {
		return provider
	}
	return session.ProviderOther
}

// GetParserLedger implements tailer.ParserStateProvider, so that the provider
// survives a restart of the daemon, which reads on from where it stopped.
func (p *Parser) GetParserLedger() tailer.ParserLedger {
	return tailer.ParserLedger{Provider: p.provider}
}

// SetParserLedger implements tailer.ParserStateProvider.
func (p *Parser) SetParserLedger(l tailer.ParserLedger) { p.provider = l.Provider }

// ResetForRotation implements the tailer's rotationResetter: the rewritten file
// is read again from its start, and may name no provider any more.
func (p *Parser) ResetForRotation() { p.provider = "" }
