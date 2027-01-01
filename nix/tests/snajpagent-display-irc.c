/* A response watermark can end just before the first deferred channel input. */
#include "store.h"
#include <assert.h>

static unsigned lookups;
static int
reject_lookup(const void *scan, ...)
{
    (void)scan;
    ++lookups;
    return -1;
}
#define snag_history_scan_record reject_lookup
#include "history_helper.c"

int
main(void)
{
    /* A peer can wake on its own timer, including on an older page.
     * Direct input and steering still require their separate delivery proof. */
    assert(display_peer_event("input_received", true));
    assert(!display_peer_event("input_received", false));
    assert(!display_peer_event("steering_added", true));
    assert(!display_peer_event("steering_added", false));
    assert(!display_peer_event("goal_started", false));
    assert(display_peer_event("irc_admitted", false));

    static struct display_page page;
    assert(!display_room_covered(&page, true, true));
    page.room.endpoint_seen = true;
    assert(display_room_covered(&page, true, false));
    assert(!display_room_covered(&page, false, false));
    page.room.timer_schedule_seen = true;
    assert(display_room_covered(&page, false, true));
    page.room.timer_schedule_seen = false;
    page.summary[0] = 'a';
    assert(display_room_covered(&page, false, false));
    page.summary[0] = 0;
    page.room.endpoint_seen = false;
    uint64_t pending[] = {30, 40};
    page.irc.irc_sources.data = (void *)pending;
    page.irc.irc_sources.len = sizeof(pending);
    page.admitted_source = 10;
    assert(display_admitted_source(&page, 10, 42));
    assert(!display_admitted_source(&page, 29, 29));
    assert(!display_admitted_source(&page, 30, 42));
    for (unsigned i = 0; i < 10; ++i)
        assert(display_admitted_source(&page, 29, 42 + i));
    assert(!lookups && page.admitted_source == 10);
    assert(!display_admitted_source(&page, 28, 42));
    assert(!display_admitted_source(&page, 39, 42));
    page.irc.irc_sources.len = 0;
    assert(!display_admitted_source(&page, 29, 42));
    assert(lookups == 3);
}
