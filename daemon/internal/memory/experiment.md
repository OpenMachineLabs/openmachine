RECORDING RUNS
Record a run when a later task could reuse its result or should not repeat
it, whatever the outcome (kept, dropped or crashed), so later tasks see what
failed too. A smoke test, a test suite or a run to debug the setup needs no
record. Record a planned run you did not do only when the reason would stop a
later task (it cannot fit, the person said no).
  om memory record --file run.md
Before you try a change, check the failed and rejected runs brief counts. One
on other software or hardware may be worth trying again: name it in
"replaces" and say what changed.

COMPARING
- Compare with a reference run of the same task, workload, input and GPUs.
  Reuse one that stands when its software matches what the job runs now;
  otherwise run it and record it first, with "status": "baseline". Name it in
  "baseline"; om works out the change.
- Copy metric, metric_definition, direction, input and measured from the
  baseline, letter for letter. If the way the metric is measured changed,
  record a new reference run.
- A run on other GPUs than its baseline is "diagnostic": a change is adopted
  or rejected only on the same GPUs.
- "adopted" is better than the baseline in its direction, for the whole job
  ("e2e"), with correctness "pass"; a change that is no better is "rejected".
  A part that got faster is "measured": "component".
- A difference within run-to-run noise adopts nothing. When runs are cheap,
  repeat the change and its baseline, and give the mean with "runs": N and the
  spread in the body; when they are costly, record the one run as rejected and
  say in the body that one run could not tell.
- When the metric is itself quality (a loss, an accuracy), correctness says
  the evaluation was untouched: the same held-out data and evaluation code.

WHAT TO WRITE
- Take every number from a tool's output, because later runs are compared
  with it; an estimate goes in the body, called one.
- gpu: the line the machine prints, as om memory guide says under NAMES.
- software: what the job runs, as tools print it: the driver (nvidia-smi
  --query-gpu=driver_version --format=csv,noheader), CUDA and each framework
  the job imports, such as "torch 2.6.0". Read it once per environment. With
  no GPU, give what the result depends on (a compiler, a runtime).
- The body is what a later reader needs to trust and reuse the result: how it
  was measured, what it shows, what it does not. For a reading (GPU use,
  memory), say what it measures, how often it was sampled and over what
  window. If another metric got worse (less memory, but slower), say so.
- When the runs settle something a later task would act on (what to keep, a
  limit), propose a conclusion with them as evidence.
- A conclusion holds for the software it was measured under. If your task
  relies on one from other software and you measure it again, supersede it
  and name the change in --reason; do not measure again only to refresh it.

  ---
  kind: "experiment"
  author: "codex"
  task: "asr-pipeline"
  workload: "batch_inference"
  machines: ["gpu-a"]
  gpu: "NVIDIA GeForce RTX 5090, 32607 MiB"
  gpu_count: 2
  software: ["driver 575.51", "cuda 12.8", "torch 2.6.0"]
  change: "Decode in 8 processes"
  measured: "e2e"
  input: "bench-200-files"
  metric: "audio_hours_per_wall_sec"
  metric_definition: "audio hours done per second of wall time, input read to verified output"
  direction: "higher"
  value: 0.191
  baseline: "EXP-20260901T100000.482913Z-1a2b3c4d"
  correctness: "pass"
  correctness_method: "check.py against the reference output exits 0"
  status: "adopted"
  ---
  The body.

  status: baseline | adopted | rejected | failed | not_run | diagnostic | invalid
  correctness: pass | fail | not_run
  with no GPU: gpu: "none" and gpu_count: 0
  optional: runs, replaces, and keys of your own (commit, seed, ...), which
  query filters on
