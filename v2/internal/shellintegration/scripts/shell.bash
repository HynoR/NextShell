# NextShell v2: the directory (OSC 7) and prompt/command marks (OSC 133), for this shell's lifetime only.
# Sourcing it again changes nothing. A child shell that inherits an exported PROMPT_COMMAND or PS0 without
# these functions stays silent.

# Percent-encodes $1 into __nextshell_out, byte by byte.
__nextshell_encode() {
  local LC_ALL=C s=$1 ch hex i
  __nextshell_out=''
  for ((i=0; i<${#s}; i++)); do
    ch=${s:i:1}
    case "$ch" in [a-zA-Z0-9/._~-]) __nextshell_out+="$ch";;
      # bash 3.2 (macOS) sign-extends bytes >= 0x80 to 16 digits; the low two are the byte.
      *) printf -v hex '%02X' "'$ch"; __nextshell_out+="%${hex: -2}";; esac
  done
}
__nextshell_emit_cwd() {
  __nextshell_encode "$PWD"
  printf '\033]7;file://localhost%s\007' "$__nextshell_out"
}

# Runs from PS0, once bash has read a whole command and before it runs it (bash 4.4 and later). The line is
# the history entry: none when the command stayed out of the history (a leading space with ignorespace).
__nextshell_preexec() {
  local line=''
  if [[ ${HISTCMD:-} != "${__nextshell_histcmd:-}" ]]; then
    line=$(HISTTIMEFORMAT= builtin fc -ln -0 2>/dev/null)
    line=${line#$'\t'}
    line=${line# }
  fi
  __nextshell_encode "${line:0:2048}"
  printf '\033]133;C;cmdline_url=%s\007' "$__nextshell_out"
}

# First in PROMPT_COMMAND: ends the last command with its status (captured just before) and starts the
# prompt. It returns that status, so the user's own hooks after it still see it.
__nextshell_prompt_start() {
  local code=${__nextshell_status:-0}
  if [[ -n ${__nextshell_seen:-} ]]; then printf '\033]133;D;%s\007' "$code"; fi
  __nextshell_seen=1
  printf '\033]133;A\007'
  __nextshell_emit_cwd
  return "$code"
}

# Last in PROMPT_COMMAND: prompt themes rebuild PS1 each time, so the end-of-prompt mark is added after
# them, every time.
__nextshell_prompt_end() {
  local code=${__nextshell_status:-0}
  case "${PS1:-}" in *'133;B'*) ;; *) PS1="${PS1:-}"'\[\033]133;B\007\]';; esac
  __nextshell_histcmd=${HISTCMD:-}
  return "$code"
}

if [[ $(declare -p PROMPT_COMMAND 2>/dev/null || true) == 'declare -a'* ]]; then
  # bash 5.1 and later: a list of hooks, which is never exported.
  if [[ " ${PROMPT_COMMAND[*]} " != *' __nextshell_prompt_start '* ]]; then
    PROMPT_COMMAND=('__nextshell_status=$?' __nextshell_prompt_start "${PROMPT_COMMAND[@]}" __nextshell_prompt_end)
  fi
else
  case "${PROMPT_COMMAND:-}" in *__nextshell_prompt_start*) ;;
    *) # Newlines keep the user's trailing semicolons and end-of-line comments working.
       PROMPT_COMMAND='__nextshell_status=$?
declare -F __nextshell_prompt_start >/dev/null || { __nextshell_prompt_start() { return "${__nextshell_status:-0}"; }; __nextshell_prompt_end() { return "${__nextshell_status:-0}"; }; }
__nextshell_prompt_start
'"${PROMPT_COMMAND:-}"'
__nextshell_prompt_end';;
  esac
fi
if (( BASH_VERSINFO[0] > 4 || BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] >= 4 )); then
  case "${PS0:-}" in *__nextshell_preexec*) ;;
    *) PS0="${PS0:-}"'$(declare -F __nextshell_preexec >/dev/null && __nextshell_preexec)';; esac
fi
__nextshell_histcmd=${HISTCMD:-}
__nextshell_emit_cwd
