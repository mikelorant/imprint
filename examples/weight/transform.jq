# Normalises Withings measure groups to the chart's input (fixtures/input.json).
#
# Accepts the Withings measure getmeas envelope
# {status, body: {measuregrps, more, ...}} and the bare
# {measuregrps: [{date, measures: [{type, value, unit}]}]} shape used by the
# legacy renderer. Envelope shape verified against the Withings OpenAPI spec
# (operationId: measure-getmeas): https://developer.withings.com/openapi.yaml
#
# Every weight reading is kept: the chart applies its own history window.

# Unwrap the Withings response envelope when status or body is present.
# In jq, 0 is truthy, so body.more is compared explicitly to true and 1.
def unwrap:
  if has("status") or has("body") then
    if .status != 0 then
      error("Withings API status \(if has("status") then .status else "missing" end) is not 0")
    elif (.body | type) != "object" then
      error("Withings API body is not an object")
    elif .body.more == true or .body.more == 1 then
      error("Withings API response has more pages (more=\(.body.more))")
    else
      .body
    end
  else
    .
  end;

# The chart silently drops a reading whose fields are not finite numbers, so
# fail here instead.
def finite($name):
  if type == "number" and (isinfinite or isnan | not) then .
  else error("\($name) is not a finite number") end;

# A measure is value x 10^unit. Dividing for a negative unit keeps the nearest
# number to the decimal, which multiplying by 0.001 and the like can miss.
def kilograms:
  if .unit < 0 then .value / pow(10; -.unit) else .value * pow(10; .unit) end;

unwrap
| {
  title: "WEIGHT",
  unit: "KG",
  readings: (
    [
      .measuregrps[]
      | . as $group
      | (.measures // [])[]
      | select(.type == 1) # weight
      | {
          timestamp: ($group.date | finite("date")),
          value: (
            {value: (.value | finite("value")), unit: (.unit | finite("unit"))}
            | kilograms
            | finite("weight")
          )
        }
    ]
    | sort_by(.timestamp)
  )
}
