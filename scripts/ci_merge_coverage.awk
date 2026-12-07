# Merge Go set profiles. Preserve each block and whether any report hit it.
function reject(message) {
    print FILENAME ":" FNR ": " message > "/dev/stderr"
    invalid = 1
    exit 1
}

FNR == 1 {
    if ($0 != "mode: set") reject("expected set coverage")
    next
}

NF != 3 || $1 !~ /:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+$/ ||
    $2 !~ /^[0-9]+$/ || $3 !~ /^[01]$/ {
    reject("invalid coverage block")
}

{
    if (!($1 in statements)) blocks[++count] = $1
    else if (statements[$1] != $2) reject("statement count changed for " $1)
    statements[$1] = $2
    if ($3 == 1) hits[$1] = 1
}

END {
    if (invalid || count == 0) exit 1
    print "mode: set"
    for (i = 1; i <= count; i++) {
        block = blocks[i]
        print block, statements[block], hits[block] + 0
    }
}
