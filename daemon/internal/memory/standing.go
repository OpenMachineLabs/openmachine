package memory

import "slices"

// judge works out how every record and conclusion stands, from the files that name it.
// The order of events does not matter, and nothing of it is stored.
//
// A record is archived if an archive names it that no restore of it lists, or if it is
// forgotten; else replaced if another record names it in replaces, else standing. A
// conclusion is archived; else superseded, by a conclusion that names it in supersedes or a
// supersede event whose replacement still exists; else pending, while it is inferred and no
// confirm names it; else live: disputed if another live one has its topic and scope, else
// current. Either is unknown once a later om's event or
// conclusion names it, and so is a later om's conclusion: this om cannot tell, and tries no rule.
func (s *store) judge() {
	// What names each file to change how it stands: events, and conclusions that supersede it.
	events, replaced := map[string][]*doc{}, map[string]*doc{}
	for _, d := range s.docs {
		id := d.str("replaces")
		switch {
		case d.folder == "events":
			events[d.str("target")] = append(events[d.str("target")], d)
		case d.folder == "knowledge" && d.str("supersedes") != "":
			events[d.str("supersedes")] = append(events[d.str("supersedes")], d)
		case d.folder == "records" && id != "" && (replaced[id] == nil || d.stamp() > replaced[id].stamp()):
			replaced[id] = d
		}
	}
	live := map[string][]*doc{}
	for _, d := range s.docs {
		// The archives of d that count: those no restore of it lists.
		var archives []string
		restored := map[string]bool{}
		for _, e := range events[d.id] {
			switch {
			case e.folder != "events" || e.later:
			case e.str("type") == "archive":
				archives = append(archives, e.id)
			case e.str("type") == "restore":
				for _, id := range e.list("archives") {
					restored[id] = true
				}
			}
		}
		d.archives = slices.DeleteFunc(archives, func(id string) bool { return restored[id] })
		named := func(kind string) bool {
			return slices.ContainsFunc(events[d.id], func(e *doc) bool {
				switch {
				case e.later:
					return kind == ""
				case e.folder == "knowledge":
					return kind == "supersede"
				}
				return e.str("type") == kind && (kind != "supersede" || s.exists(e.str("by")))
			})
		}
		d.by, d.mark = "", ""
		switch conclusion := d.folder == "knowledge"; {
		case d.folder == "events":
		case conclusion && d.later || named(""):
			d.standing = "unknown"
		case len(d.archives) > 0 || d.forgotten():
			d.standing = "archived"
		case !conclusion && replaced[d.id] != nil:
			d.standing, d.by = "replaced", replaced[d.id].id
		case !conclusion:
			d.standing = "standing"
		case named("supersede"):
			d.standing = "superseded"
		case d.str("basis") == "inferred" && !named("confirm"):
			d.standing = "pending"
		default:
			d.standing = "current"
			live[d.scope()] = append(live[d.scope()], d)
		}
	}
	// A live conclusion also says what became of its evidence. A file this om skipped, or
	// one a later om may have written, is not missing.
	for _, same := range live {
		for _, d := range same {
			if len(same) > 1 {
				d.standing = "disputed"
			}
			for _, mark := range []string{"missing", "forgotten", "replaced", "archived"} {
				if d.mark == "" && slices.ContainsFunc(d.list("evidence"), func(id string) bool {
					e := s.byID[id]
					return e == nil && mark == "missing" && !s.exists(id) || e != nil && e.folder == "records" && (e.standing == mark || mark == "forgotten" && e.forgotten())
				}) {
					d.mark = mark
				}
			}
		}
	}
}
