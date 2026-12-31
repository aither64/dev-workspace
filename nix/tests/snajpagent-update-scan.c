/* Exercise the update cursor with small deterministic steps. */
#include "store.h"
#include <assert.h>

static unsigned stages, visits, length, fail_stage, fail_visit;

int
snag_history_scan_stage(struct snag_history_scan *scan, const struct snag_journal_cursor *cut,
    size_t budget, uint64_t *staged)
{
    (void)scan;
    (void)cut;
    assert(budget == 32u * 1024u * 1024u && *staged == stages);
    *staged = ++stages;
    return stages == fail_stage ? -1 : stages < length;
}

static int
read_step(size_t budget, uint64_t *checked)
{
    assert(stages == length && budget == 32u * 1024u * 1024u && *checked == visits);
    *checked = ++visits;
    return visits == fail_visit ? -1 : visits < length + 1u;
}

#define snag_history_scan_records(scan, budget, visit, opaque, checked) read_step(budget, checked)
#include "history_helper.c"

static int
run(bool update, unsigned steps, unsigned stage_error, unsigned read_error)
{
    stages = visits = 0;
    length = steps;
    fail_stage = stage_error;
    fail_visit = read_error;
    struct protected_restore restore = {.update = update};
    uint64_t checked = 0;
    return protected_restore_scan(NULL, NULL, &restore, &checked);
}

int
main(void)
{
    assert(!run(true, 1, 0, 0) && stages == 1 && visits == 2);
    assert(!run(true, 4, 0, 0) && stages == 4 && visits == 5);
    assert(!run(true, 12, 0, 0) && stages == 12 && visits == 13);
    assert(run(true, 12, 6, 0) < 0 && stages == 6 && !visits);
    assert(run(true, 12, 0, 8) < 0 && visits == 8);
    assert(run(false, 12, 0, 0) == 1 && stages == 4 && !visits);
}
