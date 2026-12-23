# Normalises Withings measure groups to the chart's input (fixtures/input.json).
#
# The input shape {measuregrps: [{date, measures: [{type, value, unit}]}]} is
# the one the legacy renderer read. The Withings CLI's real output has not been
# inspected, so check it against this shape before relying on it. The raw HTTP
# response envelope is not handled.
#
# Every weight reading is kept: the chart applies its own history window.

# The chart silently drops a reading whose fields are not finite numbers, so
# fail here instead.
def finite($name):
  if type == "number" and (isinfinite or isnan | not) then .
  else error("\($name) is not a finite number") end;

# A measure is value x 10^unit. Dividing for a negative unit keeps the nearest
# number to the decimal, which multiplying by 0.001 and the like can miss.
def kilograms:
  if .unit < 0 then .value / pow(10; -.unit) else .value * pow(10; .unit) end;

{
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
