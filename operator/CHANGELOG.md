# Changelog

## [0.6.0](https://github.com/NilsRuiz/orbit/compare/operator-v0.5.0...operator-v0.6.0) (2026-12-04)


### Features

* **operator:** add provider and constellation to orbit_edgenode_info ([#201](https://github.com/NilsRuiz/orbit/issues/201)) ([10043e8](https://github.com/NilsRuiz/orbit/commit/10043e8c488bde3b00c9f2d50c780973e2125b10))


### Bug Fixes

* **operator:** count waves from 1 in rollout messages and Events ([#204](https://github.com/NilsRuiz/orbit/issues/204)) ([657943f](https://github.com/NilsRuiz/orbit/commit/657943ff9d411a929481f4b2075eb8f2450421d5))

## [0.5.0](https://github.com/NilsRuiz/orbit/compare/operator-v0.4.0...operator-v0.5.0) (2026-12-04)


### Features

* **infra:** the dev environment runs a fleet across GCP and Scaleway ([#185](https://github.com/NilsRuiz/orbit/issues/185)) ([1e06037](https://github.com/NilsRuiz/orbit/commit/1e060379385aff594d3b81ae28d341f30d3eb008)), closes [#176](https://github.com/NilsRuiz/orbit/issues/176)

## [0.4.0](https://github.com/NilsRuiz/orbit/compare/operator-v0.3.1...operator-v0.4.0) (2026-12-03)


### Features

* **operator:** order an agent's messages by its sequence ([#166](https://github.com/NilsRuiz/orbit/issues/166)) ([ca2f6f0](https://github.com/NilsRuiz/orbit/commit/ca2f6f02931794068ae4748577287bd0fe8c64d6))

## [0.3.1](https://github.com/NilsRuiz/orbit/compare/operator-v0.3.0...operator-v0.3.1) (2026-12-03)


### Bug Fixes

* **operator:** count a node silent since it acknowledged as pending, not stuck ([#164](https://github.com/NilsRuiz/orbit/issues/164)) ([1f4ee24](https://github.com/NilsRuiz/orbit/commit/1f4ee240bcec4f78021f775ff1ece4cf73dbe56c))

## [0.3.0](https://github.com/NilsRuiz/orbit/compare/operator-v0.2.0...operator-v0.3.0) (2026-12-02)


### Features

* **operator:** export the fleet's metrics, derived from what agents report ([#134](https://github.com/NilsRuiz/orbit/issues/134)) ([6501648](https://github.com/NilsRuiz/orbit/commit/65016482ad5fc6734e5d2f65dbdf96fb50a941ac))


### Bug Fixes

* **operator:** keep a newer status over an older heartbeat ([#133](https://github.com/NilsRuiz/orbit/issues/133)) ([616f23a](https://github.com/NilsRuiz/orbit/commit/616f23a8ba96062d9e610099b7fae7c8cf288e62))

## [0.2.0](https://github.com/NilsRuiz/orbit/compare/operator-v0.1.0...operator-v0.2.0) (2026-11-27)


### Features

* **operator:** create the KV bucket and status stream it owns ([#97](https://github.com/NilsRuiz/orbit/issues/97)) ([491e10e](https://github.com/NilsRuiz/orbit/commit/491e10e651adccee39475363470802b210b5b6a4)), closes [#87](https://github.com/NilsRuiz/orbit/issues/87)

## 0.1.0 (2026-11-26)


### Features

* **hack:** drive the compose fleet with a Rollout on a k3d hub ([#68](https://github.com/NilsRuiz/orbit/issues/68)) ([3a191c2](https://github.com/NilsRuiz/orbit/commit/3a191c282fa2f320a5c9b40e0e49e150d12529b0))
* **operator:** add pure wave planning and health gate rules ([#62](https://github.com/NilsRuiz/orbit/issues/62)) ([5526cae](https://github.com/NilsRuiz/orbit/commit/5526cae68746976982dbb558aa48f3db28dfe1a2)), closes [#45](https://github.com/NilsRuiz/orbit/issues/45)
* **operator:** add the desired-state store with revert trail ([#63](https://github.com/NilsRuiz/orbit/issues/63)) ([e02ec8d](https://github.com/NilsRuiz/orbit/commit/e02ec8d4c4bbb7dedaacab6ba26a74ecfb3b8fb7)), closes [#46](https://github.com/NilsRuiz/orbit/issues/46)
* **operator:** add the Fleet controller ([#61](https://github.com/NilsRuiz/orbit/issues/61)) ([eff0707](https://github.com/NilsRuiz/orbit/commit/eff0707052fa3512d9f2582d2a3e36cf7ed8342e)), closes [#44](https://github.com/NilsRuiz/orbit/issues/44)
* **operator:** add the Rollout controller ([#64](https://github.com/NilsRuiz/orbit/issues/64)) ([1d6d2d3](https://github.com/NilsRuiz/orbit/commit/1d6d2d3e1f831a49d4f8991e1189ab8a20364287))
* **operator:** register EdgeNodes from agent heartbeats and status events ([#60](https://github.com/NilsRuiz/orbit/issues/60)) ([17a5f66](https://github.com/NilsRuiz/orbit/commit/17a5f6624859bc89c67c86868141913485334b0e))
* **operator:** scaffold operator and fleet.orbit.io/v1alpha1 apis ([#48](https://github.com/NilsRuiz/orbit/issues/48)) ([ee44456](https://github.com/NilsRuiz/orbit/commit/ee44456669a1d0d8823a72a7e20f1d8f365f6156))


### Bug Fixes

* **operator:** bump grpc and x/net past HIGH CVEs ([#71](https://github.com/NilsRuiz/orbit/issues/71)) ([2c51d56](https://github.com/NilsRuiz/orbit/commit/2c51d561eed97792e144b23ebe51d3f592ae744a))
* **operator:** bump OpenTelemetry together, let Dependabot update the operator ([#74](https://github.com/NilsRuiz/orbit/issues/74)) ([7ecab65](https://github.com/NilsRuiz/orbit/commit/7ecab6572a056834e0033aee818532091db8eb92))
