# Normalises Withings measure groups to the chart's input (fixtures/input.json).
#
# The input shape {measuregrps: [{date, measures: [{type, value, unit}]}]} is
# the one the legacy renderer read. The Withings CLI's real output has not been
# inspected, so check it against this shape before relying on it. The raw HTTP
# response envelope is not handled.
#
# Every weight reading is kept: the chart applies its own history window.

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
      | .date as $timestamp
      | .measures[]
      | select(.type == 1) # weight
      | {timestamp: $timestamp, value: kilograms}
    ]
    | sort_by(.timestamp)
  )
}
