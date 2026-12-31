/* A missing optional history projection must not exhaust the next request. */
#include "app_internal.h"
#include <assert.h>

int
main(void)
{
    static struct app_state app;
    struct snag_response_graph graph = {0};
    struct snag_context_projection projection = {0};
    struct snag_buf body = {0};
    json_t *steering = NULL;
    app.managed_subscription_primary = app.managed_team_fallback = true;
    app.session.active_turn = true;
    app.managed_subscription_secrets.checked_config = true;
    uint64_t *used = &app.managed_subscription_local_ms;
    for (unsigned i = 0; i < 6000; ++i) {
        snag_app_response_cycle_release(&app, &graph, &steering, &projection, &body);
        assert(snag_app_managed_subscription_budget_charge(used, 1, 1));
    }
    assert(*used == 1 && app.managed_subscription_secrets.checked_config);
    assert(!snag_app_managed_subscription_budget_charge(used, 1, 5001));
    app.managed_subscription_protection_failed = true;
    snag_app_response_cycle_release(&app, &graph, &steering, &projection, &body);
    assert(app.managed_subscription_protection_failed);
}
