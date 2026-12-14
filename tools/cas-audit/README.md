# CAS Test Obligations & Pitfalls Auditor (`tools/cas-audit`)

`tools/cas-audit` は、公開 CAS 関数のテスト設計知識と実際の自動テスト実体（E2E CSV / Go 単体テスト / E2E 実行証跡）の同期漏れを機械的に検出するための監査ツール群です。

## 管理ファイル

- `obligations.json`: `docs/references/dist/doc_specs.json` に記載された全公開 CAS 機能のテスト義務台帳（Single Source of Truth）。各義務は 5 観点（`input_contract`, `mathematical_guarantee`, `algorithm_boundary`, `output_contract`, `verification_path`）と 5 段階状態（`derived` / `specified` / `implemented` / `executed` / `mutation_checked`）を持ちます。
- `pitfalls.json`: 定番の CAS 地雷・アンチパターン（Wester W2/K8/K9/K10、隠れゼロピボット、No-op 防止など）の構造化カタログ。
- `audit_obligations.py`: Python 3.10+ 標準ライブラリのみで動作する機械突合チェッカー。

## 実行例

```bash
# 基本チェック（台帳・定番地雷・E2E CSV・Go 単体テストの整合性）
python tools/cas-audit/audit_obligations.py

# doc_specs.json の全公開関数網羅を必須化
python tools/cas-audit/audit_obligations.py --require-doc-specs

# E2E ランナーの実行証跡 JSON と Executed 状態を機械照合
go run ./tools/e2e -executed-manifest .gotmp/e2e_executed.json
python tools/cas-audit/audit_obligations.py --require-doc-specs --executed-manifest .gotmp/e2e_executed.json

# 単体テスト実行
python -m unittest discover -s tools/cas-audit -p "test_*.py" -v
```
