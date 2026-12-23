def non_empty:
  if type == "string" and length > 0 then . else null end;

def fmt_gib($bytes):
  (($bytes / 1073741824) * 10 | round / 10 | tostring) as $s |
  if ($s | contains(".")) then $s else $s + ".0" end;

def fmt_uptime($ms):
  ($ms / 1000 | floor) as $total |
  ($total / 86400 | floor) as $d |
  (($total % 86400) / 3600 | floor) as $h |
  (($total % 3600) / 60 | floor) as $m |
  [
    (if $d > 0 then "\($d)d" else empty end),
    (if $h > 0 or $d > 0 then "\($h)h" else empty end),
    "\($m)m"
  ] | join(" ");

def first_obj:
  if type == "array" then (map(select(type == "object")) | first // null)
  elif type == "object" then .
  else null
  end;

def pct_of($used; $total):
  if ($total | type) == "number" and $total > 0 and ($used | type) == "number" then
    (($used / $total) * 100 | round)
  else null
  end;

if type != "array" then
  error("fastfetch input must be a JSON array")
else
  (reduce .[] as $item (
    {};
    if ($item | type) == "object"
       and ($item.type | type) == "string"
       and (($item.error // null) == null)
       and ($item.result != null)
       and (has($item.type) | not)
    then
      .[$item.type] = $item.result
    else
      .
    end
  )) as $m |

  ($m.Title // null) as $title_mod |
  ($m.OS // null) as $os_mod |
  ($m.Host // null) as $host_mod |
  ($m.Kernel // null) as $kernel_mod |
  ($m.Uptime // null) as $uptime_mod |
  ($m.Shell // null) as $shell_mod |
  ($m.CPU // null) as $cpu_mod |
  (($m.GPU // null) | first_obj) as $gpu_mod |
  ($m.Memory // null) as $mem_mod |
  (
    if ($m.Disk | type) == "array" then
      (($m.Disk | map(select(type == "object" and .mountpoint == "/")) | first)
       // ($m.Disk | first_obj))
    else null
    end
  ) as $disk_mod |
  (
    if ($m.Display | type) == "array" then
      (($m.Display | map(select(type == "object" and .primary == true)) | first)
       // ($m.Display | first_obj))
    else null
    end
  ) as $disp_mod |
  (($m.Battery // null) | first_obj) as $bat_mod |

  (
    if ($title_mod | type) == "object" then
      ([$title_mod.userName | non_empty, $title_mod.hostName | non_empty] | map(select(. != null))) as $parts |
      if ($parts | length) == 2 then ($parts | join("@"))
      elif ($parts | length) == 1 then $parts[0]
      else null
      end
    else null
    end
  ) as $title_val |

  {
    title: ($title_val // ($host_mod.name? | non_empty) // "SYSTEM"),
    os: (
      if ($os_mod | type) == "object" then
        ($os_mod.prettyName | non_empty)
        // ([$os_mod.name | non_empty, $os_mod.version | non_empty] | map(select(. != null)) | if length > 0 then join(" ") else null end)
      else null
      end
    ),
    host: (
      if ($host_mod | type) == "object" then
        ($host_mod.name | non_empty)
        // ([$host_mod.vendor | non_empty, $host_mod.family | non_empty] | map(select(. != null)) | if length > 0 then join(" ") else null end)
      else null
      end
    ),
    kernel: (
      if ($kernel_mod | type) == "object" then
        ([$kernel_mod.name | non_empty, $kernel_mod.release | non_empty] | map(select(. != null)) | if length > 0 then join(" ") else null end) as $k |
        if $k != null and ($kernel_mod.architecture | non_empty) != null then
          "\($k) (\($kernel_mod.architecture))"
        else $k
        end
      else null
      end
    ),
    uptime: (
      if ($uptime_mod | type) == "object" and ($uptime_mod.uptime | type) == "number" and $uptime_mod.uptime >= 0 then
        fmt_uptime($uptime_mod.uptime)
      else null
      end
    ),
    shell: (
      if ($shell_mod | type) == "object" then
        (($shell_mod.prettyName | non_empty) // ($shell_mod.exeName | non_empty)) as $name |
        if $name != null and ($shell_mod.version | non_empty) != null then
          "\($name) \($shell_mod.version)"
        else $name
        end
      else null
      end
    ),
    cpu: (
      if ($cpu_mod | type) == "object" then
        ($cpu_mod.cpu | non_empty) as $name |
        (($cpu_mod.cores.logical? // $cpu_mod.cores.physical?) | if type == "number" and . > 0 then . else null end) as $cores |
        if $name != null and $cores != null then
          "\($name) (\($cores) cores)"
        else $name
        end
      else null
      end
    ),
    gpu: (
      if ($gpu_mod | type) == "object" then
        ($gpu_mod.name | non_empty) as $name |
        ($gpu_mod.coreCount | if type == "number" and . > 0 then . else null end) as $cores |
        if $name != null and $cores != null then
          "\($name) (\($cores) cores)"
        else $name
        end
      else null
      end
    ),
    display: (
      if ($disp_mod | type) == "object" and ($disp_mod.output | type) == "object"
         and ($disp_mod.output.width | type) == "number"
         and ($disp_mod.output.height | type) == "number"
      then
        "\($disp_mod.output.width)x\($disp_mod.output.height)" +
        (if ($disp_mod.output.refreshRate | type) == "number" and $disp_mod.output.refreshRate > 0
         then " @ \($disp_mod.output.refreshRate | round) Hz"
         else ""
         end)
      else null
      end
    ),
    battery: (
      if ($bat_mod | type) == "object" and ($bat_mod.capacity | type) == "number" then
        "\($bat_mod.capacity | round)%" +
        (if ($bat_mod.status | non_empty) != null then " (\($bat_mod.status))" else "" end)
      else null
      end
    ),
    memory: (
      if ($mem_mod | type) == "object"
         and ($mem_mod.total | type) == "number" and $mem_mod.total > 0
         and ($mem_mod.used | type) == "number" and $mem_mod.used >= 0
      then
        pct_of($mem_mod.used; $mem_mod.total) as $pct |
        {
          used_bytes: $mem_mod.used,
          total_bytes: $mem_mod.total,
          pct: $pct,
          label: "\(fmt_gib($mem_mod.used)) / \(fmt_gib($mem_mod.total)) GiB (\($pct)%)"
        }
      else null
      end
    ),
    disk: (
      if ($disk_mod | type) == "object"
         and ($disk_mod.bytes | type) == "object"
         and ($disk_mod.bytes.total | type) == "number" and $disk_mod.bytes.total > 0
         and ($disk_mod.bytes.free | type) == "number" and $disk_mod.bytes.free >= 0
      then
        ($disk_mod.bytes.total - $disk_mod.bytes.free) as $used |
        pct_of($used; $disk_mod.bytes.total) as $pct |
        {
          mountpoint: ($disk_mod.mountpoint // "/"),
          used_bytes: $used,
          total_bytes: $disk_mod.bytes.total,
          pct: $pct,
          label: "\(fmt_gib($used)) / \(fmt_gib($disk_mod.bytes.total)) GiB (\($pct)%)"
        }
      else null
      end
    )
  }
end
