A skill is how to do one kind of task that comes back, and where it goes
wrong. Every agent on this computer reads it when a task matches its
description. Draft one only when brief names a skill candidate and your task
was of that kind, or when the person asks for one, and only while the person
is there to answer: never in a run nobody watches. An unanswered or skipped
question is not a choice.

WHAT BECOMES A SKILL
A fact about a machine or a version is a conclusion. A rule that always holds
in one project belongs in its instruction file (AGENTS.md, CLAUDE.md): propose
it, and write it there only after the person's yes. Only how to do a kind of
task, and its traps, becomes a skill.

STEPS
1 Read the records: om memory query records workload=W, om memory get ID.
  Write the skill yourself, settling what the records settle.
2 Save it with draft (below). Fix what om refuses.
3 Try it on at most 3 of those records, the failed or corrected ones first.
  If you can start a fresh agent, give it the skill and, for each record,
  the request as the person would have made it, and have it write a plan,
  running nothing; else walk each record through the skill yourself. Fix
  what a plan misses, and save the draft again.
4 Ask once, at the end of your final message, with the question draft
  printed; do not paste the skill. Three options: install (Recommended);
  show me a summary first; I want to change it together.
    install:  om skills approve SKILL --version ID --author PERSON   (ID as draft printed)
    summary:  one page: what it does, when it applies, the key values, what
              you decided yourself, its size; then ask again. The full text
              if they ask: om skills show SKILL
    change:   CHANGING IT TOGETHER
    no:       om skills reject SKILL --author PERSON [--reason TEXT]
  They want no skill for W (said before any draft):
              om skills reject --workload W --author PERSON [--reason TEXT]
  "Not now", or no answer: run nothing; the draft waits 14 days.
Never approve without the person's own yes.

CHANGING IT TOGETHER
Only when they chose it. Say what the records show, then ask at most 5
questions (2 for a fix), the one that changes the skill most first, each
with your recommendation and why: what the records cannot tell, such as a
pitfall that was chance, a value that changes each time, how strict the
steps must be, how to check it worked, what the person knows that you never
met, whether a related workload from brief belongs in it. "Use your
recommendations" ends the questions. Rewrite, save with draft --answers, try
it again (3) and ask again (4).

ASKING
With a tool for asking the person: at most 3 questions a call, 2-3 options
each, your recommendation first with "(Recommended)". Without one: one
question a message, numbered options, your recommendation first, then "or
say it your own way". If your rules forbid options written as text, ask one
plain question that names your recommendation.

A FIX, AND A SAVED DRAFT
For a fix brief names, use draft --update and show only the change. It
needs a verified record since approval: once the task works, note it as
verified, then draft.
If brief says a draft is saved, at the end of a task of its kind run
  om skills draft --again SKILL
and ask its question once more (4), the last time. If it prints no
question, do not ask. If draft says another draft waits, tell the person to
approve or reject that one first.

DRAFT
  om skills draft --workload W[,W...] --file skill.md [--answers a.json]    a new skill
  om skills draft --update SKILL --reason TEXT --file skill.md             a fix to one
  om skills draft --asked (--workload W | --from ID,ID) --file skill.md [--answers a.json]
                                                                          the person asked
  om skills draft --update SKILL --asked --reason TEXT --file skill.md    the person asked to change one
Run it in the project's folder; skill.md may be anywhere. om gathers the
records itself. skill.md is one SKILL.md:
  ---
  name: "ios-testflight-release"
  description: "Use when ... (when to use it, not the steps)"
  ---
  ## When to use      and when not
  ## Steps            one line each, values as <PLACEHOLDERS>
  ## Known pitfalls   symptom -> cause -> fix
  ## How to check     how a later task knows it worked
Write only what you would not know otherwise: no dates outside code, no
story of what happened, no command that reads a key or pipes a download
into a shell; aim for 150 lines. In a fix, change only what must change, and
give a reason for anything removed. a.json lists what was chosen together:
[{"topic": "...", "choice": "...", "by": "person"}]; "by" is "records" for
what the records settled, "agent" for your defaults. One draft waits at a
time; a new draft for the same skill replaces it, keeping the choices unless
you give new ones.

workload names, for any kind of work: nextjs-deploy-vercel, css-layout-fix,
unity-webgl-build, godot-export-android, cli-release, python-package-publish,
ios-testflight-release, android-play-upload, batch_inference, lora-finetune
