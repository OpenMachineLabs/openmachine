A skill is how to do one kind of task that comes back, and where it goes
wrong. Agents can find it with om memory brief --skill --text WORDS in its
project and read it when a task matches its description.
Draft one only when brief, or om after a write, names a skill candidate and
your task was of that kind, or when the person asks for one, and only while
the person is there to answer: never in a run nobody watches. An unanswered
or skipped question is not a choice.

WHAT BECOMES A SKILL
A fact about a machine or a version is a conclusion. A rule that always holds
in one project belongs in its instruction file (AGENTS.md, CLAUDE.md): propose
it, and write it there only after the person's yes. Only how to do a kind of
task, and its traps, becomes a skill.

STEPS
1 For a new candidate, check om memory brief --skill --text W --for project:KEY.
  Read om memory query records workload=W project=KEY and om memory get ID.
  If a group is named, compare the verified examples in each listed project.
  Check prerequisites, commands, values and outcomes. A workload name alone
  cannot tell you the procedure. Never mix groups or infer global use.
  - If a skill is offered for widening, read it first (below).
  - Draft for this project by default, even when every member has verified
    the work: omit --scope. Matching group evidence still counts.
  - If steps differ, use --scope project:KEY and count only that project's
    records. If fewer than three qualify locally, wait. Do not pool them
    or use --asked to bypass eligibility.
  - Sharing is optional. Use an offered --scope group:NAME only if the steps
    match everywhere and the person chooses it. Show them the members.
2 Save it with draft (below). Fix what om refuses.
3 Try it on at most 3 of those records, the failed or corrected ones first.
  If you can start a fresh agent, give it the skill and, for each record,
  the request as the person would have made it, and have it write a plan,
  running nothing; else walk each record through the skill yourself. Fix
  what a plan misses, and save the draft again.
4 Ask once, at the end of your final message, with the question draft
  printed; do not paste the skill. Three options: install (Recommended);
  show me a summary first; I want to change it together.
    install:  om skill approve SKILL --version ID --author PERSON   (keep any --members list)
    summary:  one page: what it does, when it applies, the key values, what
              you decided yourself, its size; then ask again. The full text
              if they ask: om skill show SKILL
    change:   CHANGING IT TOGETHER
    wider:    for a new skill only, at their request, use --scope all or review
              om memory groups and use --scope group:NAME --members KEY1,KEY2.
              For an update, change the scope separately after approval.
              Future members will also get the skill. Never widen it on your own.
    no:       om skill reject SKILL --author PERSON [--reason TEXT]
  They want no skill for W (said before any draft):
              om skill reject --workload W --author PERSON [--reason TEXT]
              (for a project not this folder's, add --scope project:KEY)
  "Not now", or no answer: run nothing and do not ask again in this session;
  after 14 days the draft counts as rejected.
Never approve without the person's own yes.
Later, when they ask to change where it applies:
  om skill scope SKILL project:KEY|group:NAME|all
Show the scope, any conflicts and the group members. After their yes run
the printed command unchanged. If stale, preview again. Check om skill list.

CHANGING IT TOGETHER
Only when they chose it. Say what the records show, then ask at most 5
questions (2 for a fix), the one that changes the skill most first, each
with your recommendation and why: what the records cannot tell, such as a
pitfall that was chance, a value that changes each time, how strict the
steps must be, how to check it worked, what the person knows that you never
met, whether a related workload from brief belongs in it. "Use your
recommendations" ends the questions. Rewrite, save with draft, try it again
(3) and ask again (4).

ASKING
With a tool for asking the person: at most 3 questions a call, 2-3 options
each, your recommendation first with "(Recommended)". Without one: one
question a message, numbered options, your recommendation first, then "or
say it your own way". If your rules forbid options written as text, ask one
plain question that names your recommendation.

A SKILL FROM ANOTHER PROJECT
When brief --skill or om names one to widen, read it before you draft. The
same name may be another way to work: if a step or a value differs here, do
not offer it; draft this project's own. If it fits as it is, ask once: a skill
of this project's own (Recommended); widen it; no skill. Say who would get it.
  own:      draft for this project (step 1), under another name
  widen:    om skill scope SKILL SCOPE   as named; it prints what their yes runs
  no:       om skill reject --workload W --scope project:KEY --author PERSON
Never widen it without their yes.

A FIX
For a fix brief or om names, use draft --update and show only the change. It
needs a verified record since approval: once the task works, note it as
verified, then draft. If draft says another draft waits, tell the person to
approve or reject that one first.

A DRAFT THAT WAITS
When brief names one and your task was of its kind, do not draft again:
om skill show SKILL prints what it is for and its version ID. Ask as in
step 4, in your own words. If show refuses it, tell the person: reject
deletes it.

DRAFT
  om skill draft --workload W[,W...] --file skill.md                    a new skill
  om skill draft --update SKILL --reason TEXT --file skill.md           a fix to one
  om skill draft --asked (--workload W | --from ID,ID) --file skill.md  the person asked
  om skill draft --update SKILL --asked --reason TEXT --file skill.md  the person asked to change one
For a new skill, run draft in the project's folder. Adding --scope project:KEY
requires that project's records to qualify on their own.
If another project uses the name, choose a different name in SKILL.md.
Use --update only to change the existing skill. Check the audience in the
approval question. The file may be anywhere. om gathers the records. When the
person explicitly requests one beyond the scopes offered, add --asked
and the requested --scope group:NAME or --scope all. skill.md is one SKILL.md:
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
give a reason for anything removed. Only one draft can wait. A new draft
for the same skill and audience replaces it.
