// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

// Environment selects a fixed set of Alipay endpoints. The zero value
// selects Sandbox. An unrecognized nonempty value is a configuration error.
type Environment string

const (
	Sandbox    Environment = "sandbox"
	Production Environment = "production"

	sandboxHost          = "https://openapi-sandbox.dl.alipaydev.com"
	productionHost       = "https://openapi.alipay.com"
	SandboxGateway       = sandboxHost + "/gateway.do"
	ProductionGateway    = productionHost + "/gateway.do"
	sandboxAppAuthURL    = "https://openauth.alipaydev.com/oauth2/appToAppAuth.htm"
	productionAppAuthURL = "https://openauth.alipay.com/oauth2/appToAppAuth.htm"
)

// Options defaults to the sandbox, V2 and public-key verification.
// Set Certificates instead of Config.AlipayPublicKey for certificate mode.
type Options struct {
	Environment  Environment
	Protocol     Protocol
	Certificates *Certificates
}

func (e Environment) normalized() Environment {
	if e == "" {
		return Sandbox
	}
	return e
}

func (e Environment) host() string {
	if e == Production {
		return productionHost
	}
	return sandboxHost
}

func (e Environment) gateway() string {
	return e.host() + "/gateway.do"
}

func (e Environment) authURL() string {
	if e == Production {
		return productionAppAuthURL
	}
	return sandboxAppAuthURL
}
