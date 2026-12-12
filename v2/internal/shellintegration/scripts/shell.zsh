# NextShell v2: the directory (OSC 7) and prompt/command marks (OSC 133), for this shell's lifetime only.
# Sourcing it again changes nothing.

# Percent-encodes $1 into __nextshell_out, byte by byte.
__nextshell_encode() {
  emulate -L zsh
  local LC_ALL=C s=$1 ch hex i
  __nextshell_out=''
  for ((i=1; i<=${#s}; i++)); do
    ch=${s[i]}
    case "$ch" in [a-zA-Z0-9/._~-]) __nextshell_out+="$ch";;
      *) printf -v hex '%%%02X' "'$ch"; __nextshell_out+="$hex";; esac
  done
}
__nextshell_emit_cwd() {
  __nextshell_encode "$PWD"
  printf '\033]7;file://localhost%s\007' "$__nextshell_out"
}

# First among the precmd hooks, so $? is still the command's: ends it with that status and starts the
# prompt, then returns the status for the hooks after it.
__nextshell_precmd() {
  local code=$?
  if [[ -n ${__nextshell_seen:-} ]]; then printf '\033]133;D;%s\007' $code; fi
  __nextshell_seen=1
  printf '\033]133;A\007'
  __nextshell_emit_cwd
  return $code
}

# Last among the precmd hooks: prompt themes rebuild PROMPT, so the end-of-prompt mark is added after them.
__nextshell_prompt_end() {
  local code=$?
  [[ ${PROMPT:-} == *'133;B'* ]] || PROMPT="${PROMPT:-}"$'%{\e]133;B\a%}'
  return $code
}

# $1 is the line as typed. One that starts with a space is meant to stay out of the history: no line then.
__nextshell_preexec() {
  emulate -L zsh
  local line=$1
  [[ $line == ' '* ]] && line=''
  __nextshell_encode "${line[1,2048]}"
  printf '\033]133;C;cmdline_url=%s\007' "$__nextshell_out"
}

typeset -ga precmd_functions preexec_functions
if (( ! ${precmd_functions[(I)__nextshell_precmd]} )); then precmd_functions=(__nextshell_precmd $precmd_functions); fi
if (( ! ${precmd_functions[(I)__nextshell_prompt_end]} )); then precmd_functions+=(__nextshell_prompt_end); fi
if (( ! ${preexec_functions[(I)__nextshell_preexec]} )); then preexec_functions+=(__nextshell_preexec); fi
__nextshell_emit_cwd
