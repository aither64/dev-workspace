/* Exercise the bounded backwards scan used for a failed Update cut. */
#include "store_lookup.c"
#include <assert.h>

static int
step(struct compact_failure *scan, const char *type, const char *field, const char *value)
{
    json_t *data = field ? json_pack("{s:s}", field, value) : json_object();
    assert(data);
    int rc = compact_failure_event(scan, NULL, 42u - scan->step, type, data, NULL, 0u);
    json_decref(data);
    return rc;
}

int
main(void)
{
    struct compact_failure scan = {0};
    assert(step(&scan, "turn_completed", NULL, NULL) < 0);
    assert(step(&scan, "turn_failed", "class", "tool") < 0);
    assert(!step(&scan, "irc_event_v2", NULL, NULL));
    assert(!step(&scan, "turn_failed", "class", "provider"));
    assert(scan.failed == 42u);
    assert(step(&scan, "response_failed", NULL, NULL) < 0);
    assert(step(&scan, "compaction_interrupted", "reason", "user") < 0);
    assert(!step(&scan, "compaction_interrupted", "reason", "error"));
    assert(step(&scan, "compaction_started", "reason", "manual") < 0);
    assert(!step(&scan, "compaction_started", "reason", "proactive"));
    assert(step(&scan, "tool_finished", NULL, NULL) < 0);
    assert(!step(&scan, "input_admitted", NULL, NULL));
    assert(!step(&scan, "turn_started", NULL, NULL));
    assert(step(&scan, "irc_admitted", NULL, NULL) < 0);
    assert(step(&scan, "input_received", NULL, NULL) == SNAG_JOURNAL_STOP_AFTER);
    assert(scan.step == 6u);
    return 0;
}
