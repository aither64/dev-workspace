/* Only the latest non-Room event can prove a closed provider failure. */
#include "store_lookup.c"
#include <assert.h>

static int
step(bool *failed, const char *type, const char *kind)
{
    json_t *data = kind ? json_pack("{s:s}", "class", kind) : json_object();
    assert(data);
    int rc = provider_failure_event(failed, NULL, 42u, type, data, NULL, 0u);
    json_decref(data);
    return rc;
}

int
main(void)
{
    bool failed = false;
    assert(!step(&failed, "irc_event_v2", NULL));
    assert(!step(&failed, "session_checkpoint", NULL));
    assert(!failed);
    assert(step(&failed, "turn_failed", "provider") == SNAG_JOURNAL_STOP_AFTER && failed);
    assert(step(&failed, "turn_failed", "tool") == SNAG_JOURNAL_STOP_AFTER && !failed);
    assert(step(&failed, "response_failed", "provider") == SNAG_JOURNAL_STOP_AFTER && !failed);
    assert(step(&failed, "turn_started", NULL) == SNAG_JOURNAL_STOP_AFTER && !failed);
    assert(step(&failed, "input_received", NULL) == SNAG_JOURNAL_STOP_AFTER && !failed);
    return 0;
}
