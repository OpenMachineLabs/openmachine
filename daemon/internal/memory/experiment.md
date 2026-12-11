RECORDING RUNS
Record each job that ran on a GPU: a training, an evaluation, a probe, a
sweep, a benchmark or a batch of generation, whether it finished, crashed or
was stopped, so later tasks see what it found, what it cost and what failed.
Record it here once you read its result, wherever it ran; when you hand a GPU
job to another agent, ask it to record the run. A smoke test or a run to debug
the setup needs no record. Record a planned run you did not do only when the
reason would stop a later task (it cannot fit, the person said no).
  om memory record --file run.md
Before you try a change, check the failed and rejected runs brief counts. One
on other software or hardware may be worth trying again: name it in
"replaces" and say what changed.

STATUS
- baseline: a reference later runs compare with: the first run of new work,
  or a measurement such as a speed.
- adopted, rejected: compared with a baseline, as below: kept or dropped.
- diagnostic: it tells something and decides nothing: a probe, a run on other
  GPUs than its baseline, a sweep (one record, its table in the body; the
  setting it picks runs again as its own record).
- failed: it crashed, ran out of memory, hung or was stopped; the body says
  how far it got. invalid: its measurement proved wrong. not_run: never run.

COMPARING
- Compare with a reference run of the same task, workload and input. Reuse
  one that stands when its software matches what the job runs now; otherwise
  run it and record it first, with "status": "baseline". Name it in
  "baseline"; om works out the change.
- Copy metric, metric_definition, direction, metric_kind, input and measured
  from the baseline, letter for letter. If the way the metric is measured
  changed, record a new reference run.
- A cost (a time, a speed, memory) depends on the GPU: a run on other GPUs
  than its baseline is "diagnostic", and a change is adopted or rejected only
  on the same GPUs. A quality the GPU does not move (an accuracy, a loss) says
  metric_kind: "quality", and compares across GPUs.
- "adopted" is better than the baseline in its direction, for the whole job
  ("e2e"), with correctness "pass"; a change that is no better is "rejected".
  A part that got faster is "measured": "component".
- A difference within run-to-run noise adopts nothing. When runs are cheap,
  repeat the change and its baseline, and give the mean with "runs": N and the
  spread in the body; when they are costly, record the one run as rejected and
  say in the body that one run could not tell.
- When the metric is a quality, correctness says the evaluation was
  untouched: the same held-out data and evaluation code.

WHAT TO WRITE
- Take every number from a tool's output, because later runs are compared
  with it. Leave out a number you do not have; never make one up. An
  estimate goes in the body, called one.
- gpu: the line the machine prints, as om memory guide says under NAMES.
- software: what the job runs, as tools print it: the driver (nvidia-smi
  --query-gpu=driver_version --format=csv,noheader), CUDA and each framework
  the job imports, such as "torch 2.6.0". Read it once per environment. With
  no GPU, give what the result depends on (a compiler, a runtime).
- hours: the wall-clock hours the job held its GPUs, when its log or its
  process says; brief adds up the GPU-hours recorded.
- metric and value are the one number the run is judged by; other numbers go
  in keys of your own (kl_text: 0.00098) and in the body. A run with no number
  (it crashed, a probe told something in words) leaves out value and the
  keys that describe it.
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
  hours: 0.4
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

  every run: task, workload, machines, gpu, gpu_count, change, status; and
  software, unless not_run
  with a value or a baseline: measured, input, metric, metric_definition,
  direction, correctness and, unless not_run, correctness_method;
  metric_kind: cost (the default) | quality
  correctness: pass | fail | not_run
  with no GPU: gpu: "none" and gpu_count: 0
  optional: hours, runs, replaces, and keys of your own (commit, seed, ...),
  which query filters on
