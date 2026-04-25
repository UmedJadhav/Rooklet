# Synthetic sensor classifier v1

Purpose: teach reproducible binary logistic training and bounded WASI serving.
Do not use it for safety decisions or infer real-world anomaly detection quality.
Data and labels are original synthetic samples, Apache-2.0, with no private data.

Inputs, in order: temperature_c [-40,125], vibration_mm_s [0,50],
pressure_kpa [0,500]. All are available at event time. Missing/imputed features
are unsupported. Version and names encode units; a silently changed unit within
bounds can still produce a plausible wrong prediction.

There are 2000 training, 600 validation and 800 test rows. Each entity contributes
20 observations; entity sets and time windows never overlap across splits.
Dataset seeds, schema, generator source hash, split memberships and exact digests
are in dataset.json. The manifest digest and plan digest are embedded in the
bundle. SHA-256 of the exact bundle is
`8ca8de7ea45b80a606b548602eacae6cbc80a95736852c8f76504a6a19464f25`.

Preprocessing is fitted only on training rows. L2 and decision threshold were
chosen using validation cost FP + 5*FN from the committed candidate grid.
Chosen L2: 0.01; threshold: 0.2. Test evaluation happened only after the immutable
freeze commit d8416c5. evaluation-started.json fences further evaluation in that
directory. A new directory reproduced every output byte without retuning.

| Held-out method | Accuracy | Precision | Recall | Average precision | Brier | Cost/event |
|---|---:|---:|---:|---:|---:|---:|
| Scratch logistic | .76125 | .50154 | .84896 | .71501 | .11590 | .38375 |
| sklearn reference | .76125 | .50154 | .84896 | .71501 | .11590 | .38375 |
| Majority normal | .76000 | 0 | 0 | .24000 | .24000 | 1.20000 |
| Temperature >55 or vibration >8 | .78625 | .58537 | .37500 | .36951 | .21375 | .81375 |

Average precision is the stepwise precision-recall summary, not trapezoidal
PR-AUC. Precision is defined as zero when there are no positive predictions.
Full confusion matrices and ten fixed calibration bins are in evaluation.json.
The model passed the predeclared AP >=.65 and cost-below-both-baselines criteria.
The rule wins raw accuracy; the model wins the declared asymmetric error cost.
These finite synthetic results have no generalization guarantee to real sensors.

On separate diagnostic entities, prevalence shift to 27/800 positives reduced
precision to .087 and AP to .281 despite .963 recall. A +18 C distribution shift
raised AP to .868 but reduced accuracy to .685 and raised cost to .405. A drift
alarm therefore cannot by itself tell whether quality improved or worsened.
Unannounced Fahrenheit conversion has counterfactual cost .761; 139/800 values
would be rejected by the serving bounds. That counterfactual includes rejected
rows and is explicitly not a served accuracy claim.

Serving: strict three-feature schema, at most 1024 request bytes and 3072 bundle
bytes; stable float64 sigmoid. Predeclared Python/WASI absolute tolerance 1e-12;
103 mean/boundary/random vectors yielded maximum error 2.22e-16. Every invocation
loads a fresh model. See Phase 9 evidence for actual cold/warm timing and limits.

Monitoring: fixed aggregate distributions, 64-key cap, 1024-sample window cap,
one-hour visibility, suppression below 32 accepted samples. No raw payloads,
entity IDs, labels or retraining. Investigate alerts using consented labeled data
and a new evaluation plan. Local control-plane telemetry is not fleet telemetry
and has no differential-privacy guarantee.

Rollback target: the original sensor-v1 bundle digest above, deployed together
with its compatible guest and config as an immutable release. The demo deploys a
threshold .99 copy, observes changed decisions, and rolls back the release with
expected-generation fencing. Never mutate the original bundle or silently retune
against its held-out labels.
