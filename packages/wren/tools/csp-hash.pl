#!/usr/bin/env perl
# Print the CSP source ('sha256-...') of the one inline script in an HTML
# page, read from a file or stdin. Fails on anything the CSP would block:
# more than one inline script, <style>, style= or on*= attributes.
use strict;
use warnings;
use Digest::SHA qw(sha256_base64);

local $/;
my $html = <>;
$html =~ s/<!--.*?-->//gs;

my @inline;
while ($html =~ m{<script\b([^>]*)>(.*?)</script\s*>}gis) {
    push @inline, $2 unless $1 =~ /\bsrc\s*=/i;
}
die "csp-hash: expected 1 inline script, found " . @inline . "\n" unless @inline == 1;
(my $markup = $html) =~ s{(<script\b[^>]*>).*?</script\s*>}{$1}gis;
die "csp-hash: inline <style> or style= is not allowed\n" if $markup =~ /<style\b|<[^>]*\sstyle\s*=/i;
die "csp-hash: inline event handler is not allowed\n" if $markup =~ /<[^>]*\son[a-z]+\s*=/i;

my $digest = sha256_base64($inline[0]);
$digest .= '=' while length($digest) % 4;
print "'sha256-$digest'\n";
