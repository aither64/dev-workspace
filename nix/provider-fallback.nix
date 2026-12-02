{ lib }:
config:
let
  keys = value: required: optional:
    builtins.isAttrs value
    && builtins.all (key: builtins.hasAttr key value) required
    && builtins.all (key: builtins.elem key (required ++ optional)) (builtins.attrNames value);
  identifier = value:
    builtins.isString value && builtins.match "[a-z0-9][a-z0-9_-]{0,62}" value != null;
  model = value:
    builtins.isString value && builtins.match "[A-Za-z0-9][A-Za-z0-9._/-]{0,254}" value != null;
  list = check: max: values:
    builtins.isList values && values != [ ] && builtins.length values <= max
    && builtins.length (lib.unique values) == builtins.length values
    && builtins.all check values;
  rule = value:
    keys value [ "id" "backend" "from" "on" "target" "continue" ] [ ]
    && builtins.isString value.id
    && builtins.match "[a-z0-9][a-z0-9._-]{0,63}" value.id != null
    && value.backend == "codex"
    && keys value.from [ "providers" ] [ "models" ]
    && list identifier 32 value.from.providers
    && (!(value.from ? models) || list model 64 value.from.models)
    && list (category: builtins.elem category [ "cyber_policy" "usage_exhausted" ]) 2 value.on
    && keys value.target [ "provider" "model" ] [ ]
    && identifier value.target.provider && model value.target.model
    && builtins.isBool value.continue;
in
config == null || (
  keys config [ "schema" "rules" ] [ "maxTransitionsPerChain" ]
  && builtins.isInt config.schema && config.schema == 1
  && builtins.isInt (config.maxTransitionsPerChain or 1)
  && (config.maxTransitionsPerChain or 1) == 1
  && builtins.isList config.rules && builtins.length config.rules <= 64
  && builtins.all rule config.rules
  && builtins.length (lib.unique (map (r: r.id) config.rules)) == builtins.length config.rules
  && builtins.stringLength (builtins.toJSON config) <= 65536
)
