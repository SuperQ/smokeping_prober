#!/bin/bash
VER=04

#CGO_ENABLED=0 go build -tags netgo -a -v  -o ./.build/linux-amd64/
CGO_ENABLED=0 go build -a -v -o ./.build/linux-amd64/
docker build -t livevision/smokeping_prober:v.${VER} .
docker push livevision/smokeping_prober:v.${VER}
