# Runs a command for at most so many seconds: perl limit.pl <seconds> <command...>
# At the limit it kills the command and everything it started. A Mac has no timeout command, and the browser and the
# commands of the app are not in the command's process group, so the whole tree is looked up.
use strict;
my $limit = shift;
my $pid = fork;
defined $pid or die "fork: $!";
if (!$pid) { setpgrp; exec @ARGV or exit 127 }
$SIG{ALRM} = sub {
  print STDERR "KILLED: still running after $limit s\n";
  my $ps = `ps -axo pid=,ppid=`;
  my %children;
  push @{$children{$2}}, $1 while $ps =~ /(\d+) +(\d+)/g;
  my @tree = ($pid);
  for (my $i = 0; $i < @tree; $i++) { push @tree, @{$children{$tree[$i]} || []} }
  kill 'KILL', @tree;
};
alarm $limit;
1 while waitpid($pid, 0) != $pid;
my $failed = $? != 0;
kill 'KILL', -$pid; # a command that failed early can leave its app behind
exit $failed;
